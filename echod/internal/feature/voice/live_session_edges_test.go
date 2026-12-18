package voice

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	cv "github.com/Fraank98/jarvis-speaker/core/casavoice"
	"github.com/HuskerMinion/techo5/echod/internal/config"
)

// edgeSession is a provider connection the test speaks for: what it sends is what the Live relay
// would deliver, and the real Engine and conversation react to it.
type edgeSession struct {
	events chan map[string]any
	pcm    chan []int16
	opened chan struct{}
	closed chan struct{}
	once   sync.Once
}

func newEdgeSession() *edgeSession {
	s := &edgeSession{events: make(chan map[string]any, 8), pcm: make(chan []int16, 8),
		opened: make(chan struct{}), closed: make(chan struct{})}
	close(s.opened)
	return s
}

func (s *edgeSession) SendPCM16([]int16) error       { return nil }
func (s *edgeSession) SendJSON(any) error            { return nil }
func (s *edgeSession) Events() <-chan map[string]any { return s.events }
func (s *edgeSession) PCM() <-chan []int16           { return s.pcm }
func (s *edgeSession) Opened() <-chan struct{}       { return s.opened }
func (s *edgeSession) Closed() <-chan struct{}       { return s.closed }
func (s *edgeSession) Token() string                 { return "edge" }
func (s *edgeSession) Close()                        { s.once.Do(func() { close(s.closed) }) }

var (
	speechStarted = map[string]any{"type": "input_audio_buffer.speech_started"}
	speechStopped = map[string]any{"type": "input_audio_buffer.speech_stopped"}
	toolCallDone  = map[string]any{"type": "response.done", "response": map[string]any{
		"output": []any{map[string]any{"type": "function_call"}}}}
)

func responseCreated(id string) map[string]any {
	return map[string]any{"type": "response.created", "response": map[string]any{"id": id}}
}

func outputAudio(kind, id string) map[string]any {
	return map[string]any{"type": "output_audio_buffer." + kind, "response_id": id}
}

// liveEdge is a Casa Voice Live turn that has just started listening on a real Engine, its relay
// replaced by a session the test controls.
func liveEdge(t *testing.T) (*conversation, *edgeSession) {
	t.Helper()
	c := idleTurn(t)
	liveTestConfig(t, config.CasaVoice{URL: "https://127.0.0.1:1", DeviceID: "fixture", Token: strings.Repeat("x", 32),
		CertificateSHA256: strings.Repeat("a", 64), Live: config.CasaVoiceLive{Enabled: true}})
	if err := config.Set().Wake(0).Realtime(true); err != nil {
		t.Fatal(err)
	}
	if err := config.Set().Wake(0).FollowUp(8); err != nil {
		t.Fatal(err)
	}
	c.be = c.casa
	c.turn = c.log.Begin(1, "", nextTurn{woke: true}.trigger())
	c.enter(phaseListening)
	c.arm(30 * time.Second)
	t.Cleanup(c.disarm)
	s := newEdgeSession()
	if !c.casa.engine.Start(nil, func(context.Context) (cv.RealtimeSession, error) { return s, nil }, nil, false) {
		t.Fatal("engine did not start")
	}
	t.Cleanup(func() {
		c.handle(event{kind: evCancel})
		c.casa.engine.Stop("test")
		streams.Wait()
	})
	e := pumpUntil(t, c, evLiveState)
	if e.text != "listening" || !c.liveReady || c.deadline == nil {
		t.Fatalf("not listening on a live deadline: %+v ready=%v", e, c.liveReady)
	}
	return c, s
}

// pumpUntil delivers events to the conversation as its loop would, up to and including the first of kind.
func pumpUntil(t *testing.T, c *conversation, kind eventKind) event {
	t.Helper()
	end := time.After(5 * time.Second)
	for {
		select {
		case e := <-c.events:
			c.turnEvent(e)
			if e.kind == kind {
				return e
			}
		case <-end:
			t.Fatalf("no event of kind %d arrived", kind)
		}
	}
}

// deliver hands the conversation what is already queued, without waiting for more.
func deliver(c *conversation) {
	for {
		select {
		case e := <-c.events:
			c.turnEvent(e)
		default:
			return
		}
	}
}

// provider is what the provider says, through the Engine's own handler.
func provider(c *conversation, raw ...map[string]any) {
	for _, r := range raw {
		c.casa.engine.ProviderEvent(r)
	}
	deliver(c)
}

// userAsks takes the turn from listening to thinking the way the provider does: the user speaks, stops,
// and a response is created.
func userAsks(t *testing.T, c *conversation) {
	t.Helper()
	provider(c, speechStarted, speechStopped, responseCreated("r1"))
	if c.Phase() != phaseThinking || c.deadline == nil {
		t.Fatalf("phase %s after the question", c.Phase())
	}
}

// replying takes a thinking turn to the middle of a spoken reply, its first audio queued.
func replying(t *testing.T, c *conversation, s *edgeSession, id string) *stream {
	t.Helper()
	provider(c, responseCreated(id), outputAudio("started", id))
	s.pcm <- []int16{7}
	pumpUntil(t, c, evStreamAudio)
	if c.Phase() != phaseReplying || c.reply.stream == nil {
		t.Fatalf("phase %s, not replying", c.Phase())
	}
	return c.reply.stream
}

func assertReleased(t *testing.T, c *conversation, s *edgeSession) {
	t.Helper()
	if c.Phase() != phaseIdle || c.deadline != nil || c.pending != nil || c.casa.engine.VoiceState() != "idle" {
		t.Fatalf("session left active: phase %s deadline %v pending %v engine %s",
			c.Phase(), c.deadline != nil, c.pending, c.casa.engine.VoiceState())
	}
	awaitValue(t, s.Closed())
}

// A tool call, or a reply that is only slow, keeps the turn thinking past the three seconds of
// silence that end a listening one. The turn is held by the thinking limit, not by the silence window.
func TestLiveThinkingOutlastsTheSilenceWindow(t *testing.T) {
	for _, name := range []string{"tool pending", "slow reply"} {
		t.Run(name, func(t *testing.T) {
			c, s := liveEdge(t)
			userAsks(t, c)
			if name == "tool pending" {
				provider(c, toolCallDone)
			}
			select {
			case <-c.deadline.C:
				t.Fatal("the turn timed out while the provider was still working")
			case <-time.After(liveSilence + 300*time.Millisecond):
			}
			if c.Phase() != phaseThinking || c.casa.engine.VoiceState() != "listening" {
				t.Fatalf("phase %s, engine %s", c.Phase(), c.casa.engine.VoiceState())
			}
			// What the tool or the slow model finally produces is still spoken.
			if name == "tool pending" {
				provider(c, responseCreated("r2"))
			}
			replying(t, c, s, "r2")
		})
	}
}

// The user talking while a tool is pending is not silence and not an interruption of a reply: the turn
// stays thinking, on the same deadline, and still answers.
func TestLiveSpeechDuringPendingToolKeepsTheTurn(t *testing.T) {
	c, s := liveEdge(t)
	userAsks(t, c)
	provider(c, toolCallDone)
	deadline := c.deadline
	provider(c, speechStarted)
	if c.Phase() != phaseThinking || c.deadline != deadline || c.pending != nil {
		t.Fatalf("speech over a pending tool changed the turn: phase %s pending %v", c.Phase(), c.pending)
	}
	provider(c, speechStopped)
	if c.Phase() != phaseThinking || c.deadline != deadline {
		t.Fatalf("end of that speech changed the turn: phase %s", c.Phase())
	}
	replying(t, c, s, "r2")
}

// The connection dropping while the tool is pending must release the turn, the engine and the relay,
// and arm nothing that opens the session again.
func TestLiveDisconnectWhileToolPendingReleasesTheTurn(t *testing.T) {
	c, s := liveEdge(t)
	userAsks(t, c)
	provider(c, toolCallDone)
	s.events <- map[string]any{"type": "transport.closed"}
	pumpUntil(t, c, evRunEnd)
	assertReleased(t, c, s)
	if c.liveReady && c.Phase() != phaseIdle {
		t.Fatal("a closed relay still counts as live")
	}
}

// Whatever the closed session or its pump still hands over is for a turn that no longer exists.
func TestLiveLateEventsAfterDisconnectChangeNothing(t *testing.T) {
	c, s := liveEdge(t)
	turn := c.turn.ID()
	userAsks(t, c)
	provider(c, toolCallDone)
	s.events <- map[string]any{"type": "transport.closed"}
	pumpUntil(t, c, evRunEnd)
	assertReleased(t, c, s)

	// From the provider: the Engine is closed to it.
	provider(c, responseCreated("r2"), outputAudio("started", "r2"), speechStarted, speechStopped)
	if len(c.events) != 0 {
		t.Fatal("the closed engine published for a provider event")
	}
	// From the backend and the old turn, already queued.
	for _, e := range []event{
		{kind: evLiveState, text: "listening"}, {kind: evLiveState, text: "thinking"},
		{kind: evLiveSpeech, text: turn}, {kind: evStreamAudio, audio: []byte{7, 0}},
		{kind: evStreamEnd}, {kind: evBargeIn}, {kind: evRunEnd}, {kind: evTimeout},
		{kind: evPlaying, reply: 1}, {kind: evPlayed, at: time.Now()},
	} {
		c.turnEvent(e)
		if c.Phase() != phaseIdle || c.deadline != nil || c.pending != nil || c.reply.stream != nil {
			t.Fatalf("late event %d moved the idle conversation: phase %s", e.kind, c.Phase())
		}
	}
}

// Speech over a reply cuts it where it is and the same session listens again for a fresh three
// seconds; the rest of the cut reply that still arrives is not played.
func TestLiveInterruptingAReplyListensOnTheSameSession(t *testing.T) {
	c, s := liveEdge(t)
	userAsks(t, c)
	stream := replying(t, c, s, "r2")
	provider(c, speechStarted)
	if !stream.ended {
		t.Fatal("the cut reply's stream stayed open")
	}
	if c.Phase() != phaseListening || !c.liveReady || !c.followUp || c.deadline == nil {
		t.Fatalf("interruption did not listen again: phase %s", c.Phase())
	}
	if left := c.liveUntil.Sub(c.now()); left > liveSilence {
		t.Fatalf("listening again with %v left", left)
	}
	if c.casa.engine.VoiceState() == "idle" {
		t.Fatal("the interruption closed the session")
	}
	// What the cut reply still sends is dropped at the backend, so no stream opens for it.
	c.casa.engineEvent(cv.EngineEvent{Kind: cv.EventAudio, Audio: []byte{9, 0}})
	if len(c.events) != 0 {
		t.Fatal("audio of the cut reply reached the conversation")
	}
	provider(c, speechStopped)
	if c.Phase() != phaseThinking {
		t.Fatalf("what the user said after cutting in was not answered: phase %s", c.Phase())
	}
}

// Silence after a reply that played out, and after one that was interrupted, ends the follow-up and
// closes the session rather than leaving the relay open.
func TestLiveSilenceAfterResponseReleasesTheSession(t *testing.T) {
	for _, name := range []string{"played out", "interrupted"} {
		t.Run(name, func(t *testing.T) {
			c, s := liveEdge(t)
			userAsks(t, c)
			replying(t, c, s, "r2")
			if name == "played out" {
				provider(c, outputAudio("stopped", "r2"))
				pumpUntil(t, c, evPlayed)
			} else {
				provider(c, speechStarted)
			}
			if c.Phase() != phaseListening || !c.liveReady || !c.followUp {
				t.Fatalf("no follow-up listening after the reply: phase %s", c.Phase())
			}
			c.turnEvent(event{kind: evTimeout})
			assertReleased(t, c, s)
		})
	}
}
