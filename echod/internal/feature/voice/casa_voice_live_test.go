package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cv "github.com/Fraank98/jarvis-speaker/core/casavoice"
	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/layout"
	"github.com/gorilla/websocket"
)

func liveTestConfig(t *testing.T, cfg config.CasaVoice) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.json")
	data, err := json.Marshal(map[string]any{"casa_voice": cfg})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	config.Use(path)
}

func liveMain(t *testing.T) (*httptest.Server, config.CasaVoice, <-chan string) {
	t.Helper()
	heartbeat := make(chan string, 8)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/satellite/v1/heartbeat" {
			http.NotFound(w, r)
			return
		}
		heartbeat <- r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"commands":[]}`))
	}))
	t.Cleanup(server.Close)
	pin := sha256.Sum256(server.Certificate().Raw)
	return server, config.CasaVoice{URL: server.URL, DeviceID: "device", Token: strings.Repeat("a", 32), CertificateSHA256: hex.EncodeToString(pin[:])}, heartbeat
}

func liveBackend() (*casaVoiceBackend, chan event) {
	events := make(chan event, 32)
	b := &casaVoiceBackend{post: func(e event) { events <- e }, muted: func() (bool, error) { return false, nil }}
	b.engine = cv.NewEngine(b.engineEvent)
	return b, events
}

func awaitValue[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
		var zero T
		return zero
	}
}

func TestLiveConfigKeepsTheRealtimePathWhenDisabled(t *testing.T) {
	_, cfg, heartbeat := liveMain(t)
	liveTestConfig(t, cfg)
	b, _ := liveBackend()
	b.over.setMode(gateRaw)
	dialed := make(chan bool, 1)
	b.dialWebRTC = func(_ context.Context, _ *cv.Client, buffered bool) (cv.RealtimeSession, error) {
		dialed <- buffered
		return nil, errors.New("test open failure")
	}
	b.dialRelay = func(context.Context, *cv.Client, cv.RelayHello) (cv.RealtimeSession, error) {
		t.Error("relay selected while disabled")
		return nil, errors.New("unexpected")
	}
	if err := b.Start(""); err != nil {
		t.Fatal(err)
	}
	if !awaitValue(t, dialed) {
		t.Fatal("buffered WebRTC not selected")
	}
	if got := awaitValue(t, heartbeat); got != "Bearer "+strings.Repeat("a", 32) {
		t.Fatal("wrong heartbeat credentials")
	}
	b.over.mu.Lock()
	mode := b.over.mode
	b.over.mu.Unlock()
	if mode != gateConfirm {
		t.Fatal("gate not reset")
	}
}

func TestLiveConfigUsesOverridesWhenPresent(t *testing.T) {
	_, cfg, heartbeat := liveMain(t)
	headers := make(chan http.Header, 1)
	relay := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err == nil {
			conn.Close()
		}
	}))
	defer relay.Close()
	pin := sha256.Sum256(relay.Certificate().Raw)
	cfg.Live = config.CasaVoiceLive{Enabled: true, Gate: "raw", URL: relay.URL, Token: strings.Repeat("b", 32), CertificateSHA256: hex.EncodeToString(pin[:])}
	liveTestConfig(t, cfg)
	b, _ := liveBackend()
	dialed := make(chan cv.RelayHello, 1)
	b.dialRelay = func(ctx context.Context, client *cv.Client, hello cv.RelayHello) (cv.RealtimeSession, error) {
		conn, err := client.Dial(ctx, "live")
		if err == nil {
			conn.Close()
		}
		dialed <- hello
		return nil, errors.New("test open failure")
	}
	b.dialWebRTC = func(context.Context, *cv.Client, bool) (cv.RealtimeSession, error) {
		t.Error("WebRTC selected while enabled")
		return nil, errors.New("unexpected")
	}
	if err := b.Start(""); err != nil {
		t.Fatal(err)
	}
	hello := awaitValue(t, dialed)
	if hello.Gate != "raw" || hello.Firmware != layout.Version {
		t.Fatalf("hello %+v", hello)
	}
	h := awaitValue(t, headers)
	if h.Get("X-Satellite-Id") != "device" || h.Get("Authorization") != "Bearer "+strings.Repeat("b", 32) {
		t.Fatal("incorrect relay identity")
	}
	if awaitValue(t, heartbeat) != "Bearer "+strings.Repeat("a", 32) {
		t.Fatal("heartbeat did not use main client")
	}
}

func TestLiveConfigRejectsUnusableOverridesWithoutDial(t *testing.T) {
	_, cfg, heartbeat := liveMain(t)
	cfg.Live = config.CasaVoiceLive{Enabled: true, URL: "https://relay.example"}
	liveTestConfig(t, cfg)
	b, events := liveBackend()
	b.dialRelay = func(context.Context, *cv.Client, cv.RelayHello) (cv.RealtimeSession, error) {
		t.Error("relay dialed")
		return nil, errors.New("unexpected")
	}
	b.dialWebRTC = func(context.Context, *cv.Client, bool) (cv.RealtimeSession, error) {
		t.Error("WebRTC dialed")
		return nil, errors.New("unexpected")
	}
	if err := b.Start(""); err != nil {
		t.Fatal(err)
	}
	ev := awaitValue(t, events)
	if ev.kind != evError || ev.code != "casa-voice-open" {
		t.Fatalf("event %+v", ev)
	}
	select {
	case <-heartbeat:
		t.Fatal("heartbeat on unusable settings")
	default:
	}
}

func TestLiveDialUsesChangedSettings(t *testing.T) {
	_, cfg, _ := liveMain(t)
	auth := make(chan string, 2)
	makeRelay := func() *httptest.Server {
		s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auth <- r.Header.Get("Authorization")
			conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err == nil {
				conn.Close()
			}
		}))
		t.Cleanup(s.Close)
		return s
	}
	first, second := makeRelay(), makeRelay()
	pin := sha256.Sum256(first.Certificate().Raw)
	cfg.Live = config.CasaVoiceLive{Enabled: true, URL: first.URL, Token: strings.Repeat("b", 32), CertificateSHA256: hex.EncodeToString(pin[:])}
	liveTestConfig(t, cfg)
	b, _ := liveBackend()
	dialed := make(chan error, 2)
	b.dialRelay = func(ctx context.Context, client *cv.Client, _ cv.RelayHello) (cv.RealtimeSession, error) {
		conn, err := client.Dial(ctx, "live")
		if err == nil {
			conn.Close()
		}
		dialed <- err
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err := b.Start(""); err != nil {
		t.Fatal(err)
	}
	if err := awaitValue(t, dialed); err != nil {
		t.Fatal(err)
	}
	if awaitValue(t, auth) != "Bearer "+strings.Repeat("b", 32) {
		t.Fatal("first settings not used")
	}
	b.engine.Stop("user")
	pin = sha256.Sum256(second.Certificate().Raw)
	cfg.Live.URL, cfg.Live.Token, cfg.Live.CertificateSHA256 = second.URL, strings.Repeat("c", 32), hex.EncodeToString(pin[:])
	liveTestConfig(t, cfg)
	if err := b.Start(""); err != nil {
		t.Fatal(err)
	}
	if err := awaitValue(t, dialed); err != nil {
		t.Fatal(err)
	}
	if awaitValue(t, auth) != "Bearer "+strings.Repeat("c", 32) {
		t.Fatal("old relay settings reused")
	}
	b.engine.Stop("user")
}

func TestLiveTransportClosureReachesEngineBeforeClosed(t *testing.T) {
	peers := make(chan *websocket.Conn, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		peers <- conn
	}))
	defer server.Close()
	pin := sha256.Sum256(server.Certificate().Raw)
	client, err := cv.NewClient(cv.Config{URL: server.URL, DeviceID: "device", Token: strings.Repeat("x", 32), CertificateSHA256: hex.EncodeToString(pin[:])})
	if err != nil {
		t.Fatal(err)
	}
	relay, err := cv.DialRelay(context.Background(), client, cv.RelayHello{Gate: "raw", Firmware: "test"})
	if err != nil {
		t.Fatal(err)
	}
	wrapped := engineRelay(relay)
	defer wrapped.Close()
	peer := awaitValue(t, peers)
	if _, _, err := peer.ReadMessage(); err != nil {
		t.Fatal(err)
	}
	peer.Close()
	awaitValue(t, relay.Closed())
	select {
	case <-wrapped.Closed():
		t.Fatal("closed became visible before the event")
	default:
	}
	if event := awaitValue(t, wrapped.Events()); event["type"] != "transport.closed" {
		t.Fatalf("event %v", event)
	}
	awaitValue(t, wrapped.Closed())
}

func TestLiveSilenceClosesTheRelayAndReleasesTheTurn(t *testing.T) {
	c, relay, _, ready := openListeningRelay(t, nil)
	start := time.Now()
	c.turnEvent(ready)
	select {
	case at := <-c.deadline.C:
		if elapsed := at.Sub(start); elapsed < 3*time.Second || elapsed > 3100*time.Millisecond {
			t.Fatalf("silence expired after %v", elapsed)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("still listening after three seconds of silence")
	}
	c.turnEvent(event{kind: evTimeout})
	awaitValue(t, relay.Closed())
	if c.Phase() != phaseIdle || c.deadline != nil || c.casa.engine.VoiceState() != "idle" || c.pending != nil {
		t.Fatal("silence left a session or follow-up active")
	}
}

func TestLiveOpeningSpeechReachesTheRelayBeforeSilence(t *testing.T) {
	// 224 frames were waiting at the second wake. The command straddles
	// frame 150, where the old three-second deadline closed the socket.
	soundingReply(t)
	var initial []int16
	for i := range 224 {
		level := noiseLevel
		if i >= 95 && i < 206 {
			level = voiceLevel
		}
		initial = append(initial, frameAt(level)...)
	}
	c, _, delivered, ready := openListeningRelay(t, initial)
	now := time.Now()
	c.now = func() time.Time { return now }
	c.turnEvent(ready)
	until := c.liveUntil
	if delay := until.Sub(now) - liveSilence; delay < 1025*time.Millisecond || delay > 1040*time.Millisecond {
		t.Fatalf("opening must account for the last speech, not trailing noise: %v", delay)
	}
	now = now.Add(575 * time.Millisecond) // partial arrives before the queued speech is through
	c.turnEvent(event{kind: evHeard, text: "play some"})
	if c.liveUntil != until {
		t.Fatal("partial transcript shortened the time left for queued speech")
	}
	timeout := time.After(8 * time.Second)
	for frames := 0; frames < 224; {
		select {
		case <-delivered:
			frames++
		case e := <-c.events:
			c.turnEvent(e)
		case <-c.deadline.C:
			t.Fatalf("silence cut off the opening after %d of 224 frames", frames)
		case <-timeout:
			t.Fatal("relay stopped sending")
		}
	}
}

func TestLiveNoiseDoesNotExtendOpeningOrCarrySpeechAcrossSessions(t *testing.T) {
	c := idleTurn(t)
	liveTestConfig(t, config.CasaVoice{Live: config.CasaVoiceLive{Enabled: true}})
	soundingReply(t)
	o := &c.casa.over
	o.begin(true)
	for range 20 {
		o.filter(frameAt(voiceLevel), false)
	}
	o.sending()
	if o.speechDelay(true) == 0 {
		t.Fatal("lost speech before the connection opened")
	}
	o.begin(true)
	for range 224 {
		o.filter(frameAt(noiseLevel), false)
	}
	o.sending()
	if o.speechDelay(true) != 0 {
		t.Fatal("non-speech or a previous session extended the silence window")
	}
}

func openListeningRelay(t *testing.T, initial []int16) (*conversation, *cv.Relay, <-chan struct{}, event) {
	t.Helper()
	c := idleTurn(t)
	delivered := make(chan struct{}, 224)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		if _, _, err = conn.ReadMessage(); err != nil {
			t.Error(err)
			return
		}
		if err = conn.WriteJSON(map[string]string{"type": "ready", "session": "trial"}); err != nil {
			t.Error(err)
			return
		}
		for {
			kind, _, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if kind == websocket.BinaryMessage {
				delivered <- struct{}{}
			}
		}
	}))
	t.Cleanup(server.Close)
	pin := sha256.Sum256(server.Certificate().Raw)
	client, err := cv.NewClient(cv.Config{URL: server.URL, DeviceID: "device", Token: strings.Repeat("x", 32), CertificateSHA256: hex.EncodeToString(pin[:])})
	if err != nil {
		t.Fatal(err)
	}
	liveTestConfig(t, config.CasaVoice{Live: config.CasaVoiceLive{Enabled: true}})
	c.be = c.casa
	c.enter(phaseListening)
	c.arm(30 * time.Second)
	t.Cleanup(c.disarm)
	relay, err := cv.DialRelay(context.Background(), client, cv.RelayHello{Gate: "raw", Firmware: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	c.casa.over.begin(true)
	if len(initial) > 0 {
		initial, _ = c.casa.over.filter(initial, false)
	}
	if !c.casa.engine.Start(nil, func(context.Context) (cv.RealtimeSession, error) {
		return engineRelay(relay), nil
	}, initial, false) {
		t.Fatal("engine did not start")
	}
	e := awaitValue(t, c.events)
	if e.kind != evLiveState || e.text != "listening" {
		t.Fatalf("unexpected event: %+v", e)
	}
	return c, relay, delivered, e
}

func TestLiveDisconnectDrainsReplyWithoutReopeningTheSession(t *testing.T) {
	for _, order := range []string{"missing stream end", "stream end first", "stream end last"} {
		t.Run(order, func(t *testing.T) {
			c := idleTurn(t)
			liveTestConfig(t, config.CasaVoice{Live: config.CasaVoiceLive{Enabled: true}})
			c.be = c.casa
			c.turn = c.log.Begin(1, "", nextTurn{woke: true}.trigger())
			c.enter(phaseReplying)
			s := newStream(0, 0, 0)
			c.reply = reply{id: 1, stream: s}
			c.turnEvent(event{kind: evStreamAudio, audio: []byte{7, 0}})
			c.turnEvent(event{kind: evPlaying, reply: 1})
			if order == "stream end first" {
				c.turnEvent(event{kind: evStreamEnd})
				c.pending = &nextTurn{followUp: true, rtResume: true}
			}
			c.casa.engineEvent(cv.EngineEvent{Kind: cv.EventRunEnd})
			c.turnEvent(awaitValue(t, c.events))
			if !s.ended || c.Phase() != phaseReplying {
				t.Fatal("terminal relay event must finish the stream and let buffered audio play")
			}
			if order == "stream end last" {
				c.turnEvent(event{kind: evStreamEnd})
			}
			if chunk := <-s.chunks; len(chunk) != 2 || chunk[0] != 7 {
				t.Fatal("lost the last audio")
			}
			if _, more := <-s.chunks; more {
				t.Fatal("stream still open")
			}
			c.turnEvent(event{kind: evPlayed, at: time.Now()})
			if c.Phase() != phaseIdle || c.pending != nil || c.deadline != nil {
				t.Fatal("playback left the ring active or tried to resume the closed relay")
			}
		})
	}
}

func TestLiveSpeechExtendsOnlyTheCurrentListeningWindow(t *testing.T) {
	c := idleTurn(t)
	liveTestConfig(t, config.CasaVoice{Live: config.CasaVoiceLive{Enabled: true}})
	c.be = c.casa
	c.enter(phaseReplying)
	c.turnEvent(event{kind: evLiveState, text: "listening"})
	if c.deadline != nil {
		t.Fatal("started counting while the reply was still playing")
	}
	c.enter(phaseListening)
	n := nextTurn{followUp: true, rtResume: true}
	c.turn = c.log.Begin(1, "", n.trigger())
	c.liveReady = true
	if c.listenFor(n) != 3*time.Second {
		t.Fatal("follow-up did not use the three-second window")
	}
	c.arm(time.Millisecond)
	defer c.disarm()
	c.turnEvent(event{kind: evLiveSpeech, text: "previous"})
	awaitValue(t, c.deadline.C)
	c.turnEvent(event{kind: evLiveSpeech, text: c.turn.ID()})
	select {
	case <-c.deadline.C:
		t.Fatal("voice did not extend the deadline")
	case <-time.After(20 * time.Millisecond):
	}
	c.turnEvent(event{kind: evLiveState, text: "thinking"})
	if c.Phase() != phaseThinking {
		t.Fatal("response preparation was treated as silence")
	}
}
