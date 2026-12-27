package voice

import (
	"context"
	"encoding/binary"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	cv "github.com/Fraank98/jarvis-speaker/core/casavoice"
	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/feature/media"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/led"
)

// casaVoiceBackend is the TECHO5 hardware/lifecycle adapter. Conversation
// semantics live in jarvis-speaker's shared Engine and its conformance suite.
type casaVoiceBackend struct {
	post       func(event)
	muted      func() (bool, error)
	mu         sync.Mutex
	client     *cv.Client
	clientKey  config.CasaVoice
	generation uint64
	prepared   *liveAdmission
	engine     *cv.Engine
	dialWebRTC func(context.Context, *cv.Client, bool) (cv.RealtimeSession, error)
	dialRelay  func(context.Context, *cv.Client, cv.RelayHello) (cv.RealtimeSession, error)
	acked      map[string]casaAck
	over       overReply
	// staleAudio is set from the moment the provider hears the user until its next reply begins: what
	// still arrives in between belongs to the reply that was cut, and would open a false one. So would
	// the packets a session sends as it opens, before any reply, and it is set from there too.
	staleAudio atomic.Bool
}

type casaAck struct {
	ok   bool
	code string
	at   time.Time
}

// relayEngineSession delivers transport.closed before exposing Closed to Engine.
// Otherwise Engine's select may observe Closed first and leave its turn active.
type relayEngineSession struct {
	cv.RealtimeSession
	events     chan map[string]any
	ended      chan string
	done, stop chan struct{}
	stopOnce   sync.Once
}

func engineRelay(session cv.RealtimeSession) *relayEngineSession {
	s := &relayEngineSession{RealtimeSession: session, events: make(chan map[string]any),
		ended: make(chan string, 1), done: make(chan struct{}), stop: make(chan struct{})}
	go func() {
		defer close(s.done)
		for {
			select {
			case <-s.stop:
				return
			case event := <-session.Events():
				if event["type"] == "transport.closed" {
					select {
					case <-session.Opened():
					default:
						reason, _ := event["reason"].(string)
						s.ended <- reason
					}
				}
				select {
				case s.events <- event:
				case <-s.stop:
					return
				}
				if event["type"] == "transport.closed" {
					return
				}
			}
		}
	}()
	return s
}

func (s *relayEngineSession) Events() <-chan map[string]any { return s.events }
func (s *relayEngineSession) Closed() <-chan struct{}       { return s.done }
func (s *relayEngineSession) OpeningEnded() <-chan string   { return s.ended }
func (s *relayEngineSession) BufferOpeningPCM(pcm []int16) error {
	return s.SendPCM16(pcm)
}

func (s *relayEngineSession) Close() {
	s.Stop("client_error")
}

func (s *relayEngineSession) Stop(reason string) {
	s.stopOnce.Do(func() {
		close(s.stop)
		if relay, ok := s.RealtimeSession.(interface{ Stop(string) }); ok {
			relay.Stop(reason)
		} else {
			s.RealtimeSession.Close()
		}
	})
}

func newCasaVoice(post func(event), muted func() (bool, error)) *casaVoiceBackend {
	b := &casaVoiceBackend{post: post, muted: muted, acked: map[string]casaAck{}}
	b.engine = cv.NewEngine(b.engineEvent)
	return b
}

func (b *casaVoiceBackend) Name() string { return "casa voice" }
func (b *casaVoiceBackend) Ready() bool  { return config.Get().CasaVoice.Ready() }

func (b *casaVoiceBackend) Audio(frame []byte) error {
	pcm := make([]int16, len(frame)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(frame[2*i:]))
	}
	send, heard := b.over.filter(pcm, b.engine.VoiceState() == "speaking")
	switch heard {
	case overSound:
		slog.Info("casa voice: checking speech over the reply")
	case overUser:
		// The provider has not heard the user yet and goes on sending the reply: what is left of it is
		// dropped, as it is when the provider is the one that hears them.
		slog.Info("casa voice: speech over the reply heard here")
		b.interruptReply()
		b.post(event{kind: evBargeIn})
	case overNoise:
		slog.Info("casa voice: the sound over the reply was not speech")
	}
	if len(send) == 0 {
		return nil
	}
	return b.engine.Audio(send)
}

// End has nothing to end: the provider's voice detection owns every turn, the first included, and
// the microphones go on reaching it.
func (b *casaVoiceBackend) End() error { return nil }

func (b *casaVoiceBackend) interruptReply() {
	b.staleAudio.Store(true)
	b.over.interrupt()
}

func (b *casaVoiceBackend) Stop() error {
	slog.Info("casa voice: stop requested by the device")
	b.mu.Lock()
	b.generation++
	b.prepared = nil
	b.mu.Unlock()
	reason := "user"
	if muted, err := b.muted(); muted || err != nil {
		reason = "privacy"
	}
	b.engine.Stop(reason)
	return nil
}

func (b *casaVoiceBackend) engineEvent(e cv.EngineEvent) {
	if e.Kind != cv.EventAudio && e.Kind != cv.EventRTPAudio {
		slog.Info("casa voice: engine event", "kind", e.Kind, "state", e.State, "action", e.Action,
			"reason", e.Reason, "code", e.Code, "stale", b.staleAudio.Load())
	}
	switch e.Kind {
	case cv.EventSession:
		led.SetEchoPhase(led.EchoConnecting)
	case cv.EventRTPAudio:
		b.over.sending()
	case cv.EventStop:
		led.SetEchoPhase(led.EchoIdle)
	case cv.EventAudio:
		if b.staleAudio.Load() {
			return
		}
		led.FeedEchoLevel(e.Audio)
		b.post(event{kind: evStreamAudio, audio: e.Audio})
	case cv.EventPlayback:
		switch e.Action {
		case "started":
			b.over.playbackStarted()
			b.staleAudio.Store(false)
		case "cleared", "stopped":
			b.staleAudio.Store(true)
		}
	case cv.EventHeard:
		b.post(event{kind: evHeard, text: e.Text})
	case cv.EventReplyText:
		b.post(event{kind: evReplyText, text: e.Text, spoken: e.Spoken})
	case cv.EventStreamEnd:
		b.post(event{kind: evStreamEnd})
	case cv.EventState:
		if config.Get().CasaVoice.Live.Enabled && (e.State == "listening" || e.State == "thinking" || e.State == "speaking") {
			b.post(event{kind: evLiveState, text: e.State})
		}
		switch e.State {
		case "listening":
			led.SetEchoPhase(led.EchoListening)
		case "user_speaking":
			led.SetEchoPhase(led.EchoUserSpeaking)
		case "thinking":
			led.SetEchoPhase(led.EchoThinking)
		case "speaking":
			led.SetEchoPhase(led.EchoSpeaking)
		}
		if e.State == "user_speaking" {
			b.interruptReply()
			b.post(event{kind: evBargeIn})
		}
	case cv.EventRunEnd:
		led.SetEchoPhase(led.EchoIdle)
		b.post(event{kind: evRunEnd})
	case cv.EventError:
		b.post(event{kind: evError, code: e.Code, msg: e.Message})
	}
}

func (b *casaVoiceBackend) telemetry() map[string]any {
	privacy := "disabled"
	if muted, err := b.muted(); err != nil {
		privacy = "unknown"
	} else if muted {
		privacy = "enabled"
	}
	playing, paused := media.Get().RemotePlaying()
	music := "stopped"
	if playing {
		music = "playing"
	}
	if paused {
		music = "paused"
	}
	volume := int(math.Round(float64(media.Get().Volume()) * 100 / media.VolumeSteps))
	return map[string]any{"privacy": privacy, "voice_state": b.engine.VoiceState(), "music_state": music, "volume": volume, "max_volume": 100, "wake_word": "enabled"}
}

func (b *casaVoiceBackend) command(client *cv.Client, command cv.Command) {
	b.mu.Lock()
	previous, seen := b.acked[command.ID]
	b.mu.Unlock()
	result := previous
	if !seen {
		result = casaAck{at: time.Now()}
		value, _ := command.Arguments["value"].(float64)
		switch command.Action {
		case "volume":
			media.Get().Set(int(math.Round(value * media.VolumeSteps / 100)))
			result.ok = true
		case "voice_volume":
			target := int(math.Round(value * media.VolumeSteps / 100))
			media.Get().SetVoiceOffset(target - media.Get().Volume())
			result.ok = true
		case "start_conversation":
			Get().Start(0)
			result.ok = true
		case "stop_conversation":
			Get().Cancel()
			result.ok = true
		case "music_pause":
			media.Get().Pause()
			result.ok = true
		case "music_resume":
			media.Get().Resume()
			result.ok = true
		default:
			result.code = "unsupported_action"
		}
		b.mu.Lock()
		b.acked[command.ID] = result
		if len(b.acked) > 32 {
			for id, item := range b.acked {
				if time.Since(item.at) > 5*time.Minute {
					delete(b.acked, id)
				}
			}
		}
		b.mu.Unlock()
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = client.Ack(ctx, command.ID, result.ok, result.code)
	}()
}
