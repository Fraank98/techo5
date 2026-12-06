package voice

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"sync"
	"time"

	cv "github.com/Fraank98/jarvis-speaker/core/casavoice"
	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/feature/media"
	"github.com/HuskerMinion/techo5/echod/internal/feature/mute"
)

// casaVoiceBackend is the TECHO5 hardware/lifecycle adapter. Conversation
// semantics live in jarvis-speaker's shared Engine and its conformance suite.
type casaVoiceBackend struct {
	post      func(event)
	mu        sync.Mutex
	client    *cv.Client
	clientKey string
	engine    *cv.Engine
	acked     map[string]casaAck
}

type casaAck struct {
	ok   bool
	code string
	at   time.Time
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err = b.beat(ctx, client)
	cancel()
	if err != nil {
		b.post(event{kind: evError, code: "casa-voice-open", msg: err.Error()})
		return nil
	}
	b.engine.Start(client, func(ctx context.Context) (cv.RealtimeSession, error) {
		return cv.DialWebRTC(ctx, client, true)
	}, nil, true)
	return nil
}

func (b *casaVoiceBackend) Audio(frame []byte) error {
	pcm := make([]int16, len(frame)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(frame[2*i:]))
	}
	return b.engine.Audio(pcm)
}

// End completes only the buffered first-turn capture. Once live, provider VAD
// owns follow-ups and barge-in; Engine.End intentionally has no live effect.
func (b *casaVoiceBackend) End() error {
	b.engine.End()
	return nil
}

func (b *casaVoiceBackend) Stop() error {
	b.engine.Stop("user")
	return nil
}

func (b *casaVoiceBackend) engineEvent(e cv.EngineEvent) {
	switch e.Kind {
	case cv.EventAudio:
		b.post(event{kind: evStreamAudio, audio: e.Audio})
	case cv.EventHeard:
		b.post(event{kind: evHeard, text: e.Text})
	case cv.EventReplyText:
		b.post(event{kind: evReplyText, text: e.Text, spoken: e.Spoken})
	case cv.EventStreamEnd:
		b.post(event{kind: evStreamEnd})
	case cv.EventRunEnd:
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
