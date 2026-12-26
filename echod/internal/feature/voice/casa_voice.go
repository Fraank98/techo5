package voice

import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	cv "github.com/Fraank98/jarvis-speaker/core/casavoice"
	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/feature/media"
	"github.com/HuskerMinion/techo5/echod/internal/feature/mute"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/led"
	"github.com/HuskerMinion/techo5/echod/internal/layout"
)

// casaVoiceBackend is the TECHO5 hardware/lifecycle adapter. Conversation
// semantics live in jarvis-speaker's shared Engine and its conformance suite.
type casaVoiceBackend struct {
	post       func(event)
	mu         sync.Mutex
	client     *cv.Client
	clientKey  string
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
	done, stop chan struct{}
	stopOnce   sync.Once
}

func engineRelay(session cv.RealtimeSession) *relayEngineSession {
	s := &relayEngineSession{RealtimeSession: session, events: make(chan map[string]any),
		done: make(chan struct{}), stop: make(chan struct{})}
	go func() {
		defer close(s.done)
		for {
			select {
			case <-s.stop:
				return
			case event := <-session.Events():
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
func (s *relayEngineSession) Close() {
	s.stopOnce.Do(func() { close(s.stop); s.RealtimeSession.Close() })
}

func newCasaVoice(post func(event)) *casaVoiceBackend {
	b := &casaVoiceBackend{post: post, acked: map[string]casaAck{}}
	b.engine = cv.NewEngine(b.engineEvent)
	go b.heartbeatLoop()
	return b
}

func (b *casaVoiceBackend) Name() string { return "casa voice" }
func (b *casaVoiceBackend) Ready() bool  { return config.Get().CasaVoice.Ready() }

func (b *casaVoiceBackend) clientFor() (*cv.Client, error) {
	settings := config.Get().CasaVoice
	key := settings.URL + "\x00" + settings.DeviceID + "\x00" + settings.CertificateSHA256 + "\x00" + settings.Token
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.client != nil && b.clientKey == key {
		return b.client, nil
	}
	client, err := cv.NewClient(cv.Config{URL: settings.URL, DeviceID: settings.DeviceID,
		Token: settings.Token, CertificateSHA256: settings.CertificateSHA256})
	if err != nil {
		return nil, err
	}
	b.client, b.clientKey = client, key
	return client, nil
}

func (b *casaVoiceBackend) Start(string) error {
	if !b.Ready() {
		return fmt.Errorf("casa voice is not configured")
	}
	client, err := b.clientFor()
	if err != nil {
		b.post(event{kind: evError, code: "casa-voice-open", msg: err.Error()})
		return nil
	}
	settings := config.Get().CasaVoice
	admit := func(ctx context.Context) error {
		check, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return b.beat(check, client)
	}
	var relayClient *cv.Client
	gate := "gate"
	if settings.Live.Enabled {
		mode, ok := parseGateMode(settings.Live.Gate)
		if ok {
			gate = settings.Live.Gate
		}
		b.over.setMode(mode)
		relaySettings, usable := settings.RelaySettings()
		if !usable {
			b.post(event{kind: evError, code: "casa-voice-open", msg: "casa voice: invalid relay configuration"})
			return nil
		}
		relayClient, err = cv.NewClient(cv.Config{URL: relaySettings.URL, DeviceID: relaySettings.DeviceID,
			Token: relaySettings.Token, CertificateSHA256: relaySettings.CertificateSHA256})
		if err != nil {
			b.post(event{kind: evError, code: "casa-voice-open", msg: err.Error()})
			return nil
		}
	} else {
		b.over.setMode(gateConfirm)
		if err := admit(context.Background()); err != nil {
			b.post(event{kind: evError, code: "casa-voice-open", msg: err.Error()})
			return nil
		}
	}
	// A follow-up finds the session open and starts nothing: what the filter knows of it still holds.
	if b.engine.VoiceState() == "idle" {
		b.over.begin(settings.Live.Enabled)
		b.staleAudio.Store(true)
	}
	// The first sentence goes to the provider as audio, as every one after it does, and not as text from
	// the paired recognizer. That one fused the name with the word after it: "Jarvis, mi dai la ricetta"
	// came back as "mi smidai", "li smide", "chismire" and "Jarvis-Suita" in four conversations in a row
	// (2026-12-09 and -10), from the microphones' own audio as from the chain's, and the provider
	// answered the made-up word.
	b.engine.Start(client, func(ctx context.Context) (cv.RealtimeSession, error) {
		if settings.Live.Enabled {
			// While the heartbeat is outstanding, keep the opening in Engine's
			// PCM buffer rather than blocking the 64-frame send queue.
			start := time.Now()
			if err := admit(ctx); err != nil {
				return nil, err
			}
			admitted := time.Now()
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			hello := cv.RelayHello{Gate: gate, Firmware: layout.Version}
			if b.dialRelay != nil {
				return b.dialRelay(ctx, relayClient, hello)
			}
			session, err := cv.DialRelay(ctx, relayClient, hello)
			if err != nil {
				return nil, err
			}
			dialed := time.Now()
			go func() {
				select {
				case <-session.Opened():
					slog.Info("casa voice: live ready", "admit_ms", admitted.Sub(start).Milliseconds(),
						"dial_ms", dialed.Sub(admitted).Milliseconds(), "ready_ms", time.Since(dialed).Milliseconds())
				case <-session.Closed():
				}
			}()
			return engineRelay(session), nil
		}
		if b.dialWebRTC != nil {
			return b.dialWebRTC(ctx, client, true)
		}
		return cv.DialWebRTC(ctx, client, true)
	}, nil, false)
	return nil
}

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
	b.engine.Stop("user")
	return nil
}

func (b *casaVoiceBackend) engineEvent(e cv.EngineEvent) {
	if e.Kind != cv.EventAudio && e.Kind != cv.EventRTPAudio {
		slog.Info("casa voice: engine event", "kind", e.Kind, "state", e.State, "action", e.Action,
			"reason", e.Reason, "code", e.Code, "heard", e.Text, "stale", b.staleAudio.Load())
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
	if muted, err := mute.Get().Muted(); err != nil {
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

func (b *casaVoiceBackend) beat(ctx context.Context, client *cv.Client) error {
	commands, err := client.Heartbeat(ctx, b.telemetry())
	if err != nil {
		return err
	}
	for _, command := range commands {
		b.command(client, command)
	}
	return nil
}

func (b *casaVoiceBackend) heartbeatLoop() {
	for {
		time.Sleep(2 * time.Second)
		if !b.Ready() {
			continue
		}
		client, err := b.clientFor()
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = b.beat(ctx, client)
		cancel()
	}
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
