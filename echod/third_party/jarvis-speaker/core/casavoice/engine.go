package casavoice

import (
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"sync"
	"time"
)

// FirstTurnClient is the privacy-fenced Mimir and provider-receipt boundary.
type FirstTurnClient interface {
	Presence(context.Context, bool) error
	Transcribe(context.Context, []byte) (Transcript, error)
	Stop(context.Context, string, string) error
}

// Session is the actual WebRTC transport used by the production engine.
type RealtimeSession interface {
	SendPCM16([]int16) error
	SendJSON(any) error
	Events() <-chan map[string]any
	PCM() <-chan []int16
	Opened() <-chan struct{}
	Closed() <-chan struct{}
	Token() string
	Close()
}

type DialFunc func(context.Context) (RealtimeSession, error)

// Only an admitted Live relay can hold PCM locally until the provider is ready.
// WebRTC and locally transcribed turns must wait for Opened as before.
type openingBuffer interface {
	// Enqueue only: this runs under the generation lock and must not perform I/O.
	BufferOpeningPCM([]int16) error
	Stop(reason string)
}

type EngineEvent struct {
	Kind       string
	Buffered   bool
	Enabled    bool
	Open       bool
	PCMBytes   int
	Event      map[string]any
	State      string
	Action     string
	ResponseID string
	Reason     string
	Text       string
	Spoken     bool
	Code       string
	Message    string
	Audio      []byte
}

const (
	EventSession    = "session"
	EventMicrophone = "microphone"
	EventPresence   = "asr_presence"
	EventTranscribe = "asr_transcribe"
	EventRTPFlush   = "rtp_flush"
	EventRealtime   = "realtime"
	EventState      = "state"
	EventPlayback   = "playback"
	EventMusic      = "music"
	EventRTPAudio   = "rtp_audio"
	EventStop       = "stop"
	EventAudio      = "audio"
	EventHeard      = "heard"
	EventReplyText  = "reply_text"
	EventStreamEnd  = "stream_end"
	EventRunEnd     = "run_end"
	EventError      = "error"
)

// Engine owns one conversation generation. Device adapters only translate
// EngineEvent into their native audio/LED operations and feed microphone PCM.
type Engine struct {
	emit    func(EngineEvent)
	eventMu sync.Mutex
	mu      sync.Mutex

	client      FirstTurnClient
	session     RealtimeSession
	staging     RealtimeSession
	cancel      context.CancelFunc
	generation  uint64
	opening     bool
	microphone  bool
	pre         []int16
	asr         bool
	captureEnd  chan struct{}
	captureDone bool

	text         strings.Builder
	audioActive  bool
	responseID   string
	userSpeaking bool
	music        bool
	ducked       bool
}

func NewEngine(emit func(EngineEvent)) *Engine {
	return &Engine{emit: emit}
}

func (e *Engine) publish(event EngineEvent) {
	e.eventMu.Lock()
	defer e.eventMu.Unlock()
	e.emit(event)
}

func (e *Engine) setMicrophone(enabled bool) {
	e.mu.Lock()
	changed := e.microphone != enabled
	e.microphone = enabled
	e.mu.Unlock()
	if changed {
		e.publish(EngineEvent{Kind: EventMicrophone, Enabled: enabled})
	}
}

func (e *Engine) state(state string) {
	e.publish(EngineEvent{Kind: EventState, State: state})
}

// Start ignores a duplicate wake while this generation is active. initial is
// the actual buffered wake PCM, not an estimated wall-clock interval.
func (e *Engine) Start(client FirstTurnClient, dial DialFunc, initial []int16, asr bool) bool {
	e.mu.Lock()
	if e.opening || e.session != nil {
		e.mu.Unlock()
		return false
	}
	e.generation++
	e.client = client
	e.opening = true
	e.asr = asr
	e.pre = append(e.pre[:0], initial...)
	e.captureEnd = make(chan struct{})
	e.captureDone = false
	e.text.Reset()
	e.audioActive = false
	e.responseID = ""
	e.userSpeaking = false
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	gen := e.generation
	e.mu.Unlock()

	e.publish(EngineEvent{Kind: EventSession, Buffered: true})
	if asr {
		e.mu.Lock()
		e.microphone = false
		e.mu.Unlock()
		e.publish(EngineEvent{Kind: EventMicrophone, Enabled: false})
	} else {
		e.setMicrophone(true)
	}
	go e.open(ctx, client, dial, gen)
	return true
}

// End marks local end-of-speech for the buffered first turn. Subsequent turns
// remain provider-VAD owned and do not call End on the live session.
func (e *Engine) End() {
	e.mu.Lock()
	if e.opening && e.asr && !e.captureDone {
		e.captureDone = true
		close(e.captureEnd)
	}
	e.mu.Unlock()
}

func (e *Engine) open(ctx context.Context, client FirstTurnClient, dial DialFunc, gen uint64) {
	session, err := dial(ctx)
	if err != nil {
		e.fail(gen, "casa-voice-open", err)
		return
	}
	e.mu.Lock()
	if e.generation != gen {
		e.mu.Unlock()
		session.Close()
		return
	}
	asr := e.asr
	buffered := 0
	// Stop takes ownership before a single sample can enter the send queue.
	e.staging = session
	if relay, ok := session.(openingBuffer); ok && !asr {
		// Count the prefix against the opening limit until ready.
		buffered = len(e.pre)
		if buffered > 0 {
			err = relay.BufferOpeningPCM(e.pre)
		}
	}
	e.mu.Unlock()
	if err != nil {
		// The relay can reject hello before the adapter forwards its event.
		if err == relayClosed("other_device") {
			e.endOpening(gen, "other_device")
		} else {
			e.fail(gen, "casa-voice-audio", err)
		}
		return
	}
	var ended <-chan string
	if source, ok := session.(interface{ OpeningEnded() <-chan string }); ok {
		ended = source.OpeningEnded()
	}
	select {
	case <-session.Opened():
	case <-ctx.Done():
		return
	case reason := <-ended:
		e.endOpening(gen, reason)
		return
	case <-time.After(15 * time.Second):
		e.fail(gen, "casa-voice-open", fmt.Errorf("data channel timeout"))
		return
	}

	e.mu.Lock()
	if e.generation != gen {
		e.mu.Unlock()
		return
	}
	e.pre = e.pre[buffered:]
	end := e.captureEnd
	e.mu.Unlock()
	if buffered > 0 {
		e.publish(EngineEvent{Kind: EventRTPAudio, PCMBytes: 2 * buffered})
	}
	if asr {
		select {
		case <-end:
		case <-ctx.Done():
			return
		case <-time.After(9 * time.Second):
			// Preserve the original ordered PCM when local recognition cannot
			// complete within the Echo Plus headroom.
			e.mu.Lock()
			if e.generation != gen {
				e.mu.Unlock()
				return
			}
			e.asr = false
			e.mu.Unlock()
			asr = false
		}
	}

	var clip []int16
	if asr {
		e.mu.Lock()
		if gen != e.generation {
			e.mu.Unlock()
			return
		}
		clip, e.pre = e.pre, nil
		e.mu.Unlock()
	}
	submitted := false
	if asr && len(clip) > 0 {
		var err error
		submitted, err = e.submitFirstTurn(ctx, client, session, clip)
		if err != nil {
			if !e.current(gen) {
				return
			}
			e.publish(EngineEvent{Kind: EventPresence, Open: false})
			if submitted {
				e.fail(gen, "initial_text_send_failed", err)
				return
			}
			e.publish(EngineEvent{Kind: EventRTPFlush, PCMBytes: 2 * len(clip)})
			e.mu.Lock()
			if gen != e.generation {
				e.mu.Unlock()
				return
			}
			e.pre = append(clip, e.pre...)
			e.mu.Unlock()
		}
	}
	for {
		e.mu.Lock()
		if gen != e.generation {
			e.mu.Unlock()
			return
		}
		pre := e.pre
		e.pre = nil
		e.mu.Unlock()
		if len(pre) > 0 {
			if err := session.SendPCM16(pre); err != nil {
				e.fail(gen, "casa-voice-audio", err)
				return
			}
			if !e.current(gen) {
				return
			}
			e.publish(EngineEvent{Kind: EventRTPAudio, PCMBytes: 2 * len(pre)})
		}
		e.mu.Lock()
		if gen != e.generation {
			e.mu.Unlock()
			return
		}
		if len(e.pre) == 0 {
			e.staging = nil
			e.session = session
			e.opening = false
			e.cancel = nil
			e.mu.Unlock()
			break
		}
		e.mu.Unlock()
	}
	e.setMicrophone(true)
	if !submitted {
		e.state("listening")
	}
	go e.pump(session, gen)
}

func (e *Engine) submitFirstTurn(ctx context.Context, client FirstTurnClient, session RealtimeSession, clip []int16) (bool, error) {
	if len(clip) < 1 || len(clip) > 16000*12 {
		return false, fmt.Errorf("invalid first-turn clip")
	}
	pcm := make([]byte, 2*len(clip))
	for i, sample := range clip {
		binary.LittleEndian.PutUint16(pcm[2*i:], uint16(sample))
	}
	e.publish(EngineEvent{Kind: EventPresence, Open: true})
	e.publish(EngineEvent{Kind: EventTranscribe, PCMBytes: len(pcm)})
	asrCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if err := client.Presence(asrCtx, true); err != nil {
		return false, err
	}
	defer func() {
		release, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = client.Presence(release, false)
	}()
	result, err := client.Transcribe(asrCtx, pcm)
	if err != nil {
		return false, err
	}
	messages, err := firstTurnMessages(result)
	if err != nil {
		return false, err
	}
	for _, message := range messages {
		if err := session.SendJSON(message); err != nil {
			// Once enqueue starts there is no audio retry of the same turn.
			return true, err
		}
		e.publish(EngineEvent{Kind: EventRealtime, Event: message.(map[string]any)})
	}
	e.publish(EngineEvent{Kind: EventPresence, Open: false})
	e.setMicrophone(true)
	e.state("thinking")
	return true, nil
}

func (e *Engine) current(gen uint64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return gen == e.generation
}

func (e *Engine) endOpening(gen uint64, reason string) {
	if e.current(gen) {
		e.publish(EngineEvent{Kind: EventRunEnd, Reason: reason})
		e.stopGeneration(gen, reason)
	}
}

func (e *Engine) fail(gen uint64, code string, err error) {
	if !e.current(gen) {
		return
	}
	e.publish(EngineEvent{Kind: EventError, Code: code, Message: err.Error()})
	e.stopGeneration(gen, "client_error")
}

func (e *Engine) Audio(pcm []int16) error {
	e.mu.Lock()
	if e.session != nil {
		session := e.session
		e.mu.Unlock()
		if err := session.SendPCM16(pcm); err != nil {
			return err
		}
		e.publish(EngineEvent{Kind: EventRTPAudio, PCMBytes: 2 * len(pcm)})
		return nil
	}
	if !e.opening {
		e.mu.Unlock()
		return nil
	}
	if len(e.pre)+len(pcm) > 16000*12 {
		e.mu.Unlock()
		return fmt.Errorf("casa voice: wake buffer exceeded")
	}
	e.pre = append(e.pre, pcm...)
	e.mu.Unlock()
	return nil
}

func (e *Engine) Stop(reason string) {
	e.stopGeneration(0, reason)
}

func (e *Engine) stopGeneration(gen uint64, reason string) {
	e.mu.Lock()
	if (gen != 0 && gen != e.generation) || (!e.opening && e.session == nil) {
		e.mu.Unlock()
		return
	}
	e.generation++
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	session := e.session
	staging := e.staging
	e.staging = nil
	client := e.client
	e.session = nil
	e.opening = false
	e.pre = nil
	e.text.Reset()
	responseID := e.responseID
	e.responseID = ""
	e.audioActive = false
	microphone := e.microphone
	e.microphone = false
	ducked := e.ducked
	e.ducked = false
	e.mu.Unlock()

	if microphone {
		e.publish(EngineEvent{Kind: EventMicrophone, Enabled: false})
	}
	if responseID != "" {
		e.publish(EngineEvent{Kind: EventPlayback, Action: "cleared", ResponseID: responseID})
	}
	if ducked {
		e.publish(EngineEvent{Kind: EventMusic, State: "restore"})
	}
	transport := session
	if transport == nil {
		transport = staging
	}
	if transport != nil {
		if relay, ok := transport.(openingBuffer); ok {
			relay.Stop(reason)
		} else {
			transport.Close()
		}
	}
	e.publish(EngineEvent{Kind: EventStop, Reason: reason})
	if session != nil && client != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			_ = client.Stop(ctx, session.Token(), reason)
		}()
	}
}

func (e *Engine) SetMusic(playing bool) {
	e.mu.Lock()
	e.music = playing
	restore := !playing && e.ducked
	e.ducked = e.ducked && playing
	e.mu.Unlock()
	if restore {
		e.publish(EngineEvent{Kind: EventMusic, State: "restore"})
	}
}

func (e *Engine) VoiceState() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.audioActive {
		return "speaking"
	}
	if e.opening || e.session != nil {
		return "listening"
	}
	return "idle"
}

func (e *Engine) pump(session RealtimeSession, gen uint64) {
	for {
		select {
		case <-session.Closed():
			return
		case pcm := <-session.PCM():
			data := make([]byte, 2*len(pcm))
			for i, sample := range pcm {
				binary.LittleEndian.PutUint16(data[2*i:], uint16(sample))
			}
			e.mu.Lock()
			if gen != e.generation || session != e.session {
				e.mu.Unlock()
				continue
			}
			e.audioActive = true
			e.mu.Unlock()
			e.publish(EngineEvent{Kind: EventAudio, Audio: data})
		case raw := <-session.Events():
			if e.current(gen) {
				e.ProviderEvent(raw)
			}
		}
	}
}

func (e *Engine) ProviderEvent(raw map[string]any) {
	e.mu.Lock()
	active := e.opening || e.session != nil
	e.mu.Unlock()
	if !active {
		return
	}
	kind, _ := raw["type"].(string)
	switch kind {
	case "conversation.item.input_audio_transcription.completed":
		text, _ := raw["transcript"].(string)
		e.publish(EngineEvent{Kind: EventHeard, Text: strings.TrimSpace(text)})
	case "response.created":
		response, _ := raw["response"].(map[string]any)
		id, _ := response["id"].(string)
		e.mu.Lock()
		e.responseID = id
		e.text.Reset()
		e.audioActive = false
		e.mu.Unlock()
		e.state("thinking")
	case "response.output_audio_transcript.delta", "response.audio_transcript.delta":
		delta, _ := raw["delta"].(string)
		e.mu.Lock()
		e.text.WriteString(delta)
		e.mu.Unlock()
	case "response.output_audio_transcript.done", "response.audio_transcript.done":
		text, _ := raw["transcript"].(string)
		e.mu.Lock()
		e.text.Reset()
		e.text.WriteString(text)
		e.mu.Unlock()
	case "input_audio_buffer.speech_started":
		e.mu.Lock()
		e.userSpeaking = true
		active := e.audioActive
		e.audioActive = false
		e.mu.Unlock()
		if active {
			e.publish(EngineEvent{Kind: EventStreamEnd})
		}
		e.setMicrophone(true)
		e.state("user_speaking")
	case "input_audio_buffer.speech_stopped":
		e.mu.Lock()
		e.userSpeaking = false
		e.mu.Unlock()
		e.state("thinking")
	case "output_audio_buffer.started":
		id, _ := raw["response_id"].(string)
		e.mu.Lock()
		e.responseID = id
		e.audioActive = true
		duck := e.music && !e.ducked
		e.ducked = e.ducked || e.music
		user := e.userSpeaking
		e.mu.Unlock()
		if duck {
			e.publish(EngineEvent{Kind: EventMusic, State: "duck"})
		}
		e.publish(EngineEvent{Kind: EventPlayback, Action: "started", ResponseID: id})
		if user {
			e.state("user_speaking")
		} else {
			e.state("speaking")
		}
	case "output_audio_buffer.cleared":
		id, _ := raw["response_id"].(string)
		e.finishPlayback("cleared", id)
	case "output_audio_buffer.stopped":
		id, _ := raw["response_id"].(string)
		e.finishPlayback("stopped", id)
	case "response.done":
		response, _ := raw["response"].(map[string]any)
		if responseCalls(response) {
			return
		}
		e.mu.Lock()
		text := strings.TrimSpace(e.text.String())
		e.text.Reset()
		spoken := e.audioActive
		e.mu.Unlock()
		if text != "" {
			e.publish(EngineEvent{Kind: EventReplyText, Text: text, Spoken: spoken})
		}
		// response.done is not output drain and never closes the conversation.
	case "transport.closed":
		e.publish(EngineEvent{Kind: EventRunEnd})
		e.Stop("network")
	case "error":
		e.publish(EngineEvent{Kind: EventError, Code: "casa-voice-realtime", Message: "Casa Voice Realtime ha chiuso la sessione."})
	}
}

func responseCalls(response map[string]any) bool {
	output, _ := response["output"].([]any)
	for _, entry := range output {
		if item, _ := entry.(map[string]any); item["type"] == "function_call" {
			return true
		}
	}
	return false
}

func (e *Engine) finishPlayback(action, responseID string) {
	e.mu.Lock()
	if e.responseID != responseID {
		e.mu.Unlock()
		return
	}
	e.responseID = ""
	e.audioActive = false
	restore := e.ducked
	e.ducked = false
	user := e.userSpeaking
	e.mu.Unlock()
	e.publish(EngineEvent{Kind: EventStreamEnd})
	e.publish(EngineEvent{Kind: EventPlayback, Action: action, ResponseID: responseID})
	if restore {
		e.publish(EngineEvent{Kind: EventMusic, State: "restore"})
	}
	if user {
		e.state("user_speaking")
	} else {
		e.state("listening")
	}
}
