package voice

import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	cv "github.com/Fraank98/jarvis-speaker/core/casavoice"
	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/feature/media"
	"github.com/HuskerMinion/techo5/echod/internal/feature/mute"
)

type casaVoiceBackend struct {
	post        func(event)
	mu          sync.Mutex
	client      *cv.Client
	clientKey   string
	session     *cv.WebRTC
	cancel      context.CancelFunc
	generation  int
	opening     bool
	pre         []int16
	text        strings.Builder
	audioActive bool
	acked       map[string]casaAck
}

type casaAck struct {
	ok   bool
	code string
	at   time.Time
}

func newCasaVoice(post func(event)) *casaVoiceBackend {
	b := &casaVoiceBackend{post: post, acked: map[string]casaAck{}}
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
	b.mu.Lock()
	if b.session != nil {
		b.text.Reset()
		b.audioActive = false
		b.mu.Unlock()
		return nil
	}
	if b.opening {
		b.mu.Unlock()
		return nil
	}
	if !config.Get().CasaVoice.Ready() {
		b.mu.Unlock()
		return fmt.Errorf("casa voice is not configured")
	}
	b.generation++
	gen := b.generation
	b.opening = true
	b.pre = nil
	b.text.Reset()
	b.audioActive = false
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	b.mu.Unlock()
	client, err := b.clientFor()
	if err != nil {
		b.failStart(gen, err)
		return nil
	}
	if err := b.beat(ctx, client); err != nil {
		b.failStart(gen, err)
		return nil
	}
	go b.open(ctx, client, gen)
	return nil
}

func (b *casaVoiceBackend) open(ctx context.Context, client *cv.Client, gen int) {
	session, err := cv.DialWebRTC(ctx, client, true)
	b.mu.Lock()
	if gen != b.generation {
		b.mu.Unlock()
		if session != nil {
			session.Close()
		}
		return
	}
	if err != nil {
		b.opening = false
		b.cancel = nil
		b.mu.Unlock()
		b.post(event{kind: evError, code: "casa-voice-open", msg: err.Error()})
		return
	}
	b.mu.Unlock()
	select {
	case <-session.Opened():
	case <-ctx.Done():
		session.Close()
		return
	case <-time.After(15 * time.Second):
		session.Close()
		return
	}
	b.mu.Lock()
	clip := b.pre
	b.pre = nil
	b.mu.Unlock()
	if len(clip) > 0 {
		asrCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		err := cv.SubmitFirstTurn(asrCtx, client, session, clip)
		cancel()
		if err != nil {
			slog.Warn("casa voice: first-turn ASR failed; using original PCM", "err", err)
			b.mu.Lock()
			b.pre = append(clip, b.pre...)
			b.mu.Unlock()
		} else {
			slog.Info("casa voice: first-turn text submitted from Mimir")
		}
	}
	// Keep the session unpublished while the initial history drains. New live
	// audio therefore stays in pre instead of overtaking it or sharing Opus's
	// stateful encoder concurrently with the flush.
	for {
		b.mu.Lock()
		if gen != b.generation {
			b.mu.Unlock()
			session.Close()
			return
		}
		pre := b.pre
		b.pre = nil
		b.mu.Unlock()
		if len(pre) > 0 {
			if err := session.SendPCM16(pre); err != nil {
				session.Close()
				b.postFor(gen, event{kind: evError, code: "casa-voice-audio", msg: err.Error()})
				return
			}
		}
		b.mu.Lock()
		if len(b.pre) == 0 {
			b.session = session
			b.opening = false
			b.cancel = nil
			b.mu.Unlock()
			break
		}
		b.mu.Unlock()
	}
	slog.Info("casa voice: WebRTC session created")
	go b.pump(session, gen)
}

func (b *casaVoiceBackend) failStart(gen int, err error) {
	b.mu.Lock()
	if gen == b.generation {
		b.opening = false
		if b.cancel != nil {
			b.cancel()
			b.cancel = nil
		}
	}
	b.mu.Unlock()
	b.postFor(gen, event{kind: evError, code: "casa-voice-open", msg: err.Error()})
}

func (b *casaVoiceBackend) Audio(frame []byte) error {
	pcm := make([]int16, len(frame)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(frame[2*i:]))
	}
	b.mu.Lock()
	if b.session != nil {
		session := b.session
		b.mu.Unlock()
		return session.SendPCM16(pcm)
	}
	if !b.opening {
		b.mu.Unlock()
		return nil
	}
	if len(b.pre)+len(pcm) > 16000*12 {
		b.mu.Unlock()
		return fmt.Errorf("casa voice: wake buffer exceeded")
	}
	b.pre = append(b.pre, pcm...)
	b.mu.Unlock()
	return nil
}

// End intentionally does nothing: Casa Voice's semantic VAD owns turn completion.
func (b *casaVoiceBackend) End() error { return nil }

func (b *casaVoiceBackend) Stop() error {
	b.mu.Lock()
	b.generation++
	if b.cancel != nil {
		b.cancel()
		b.cancel = nil
	}
	session := b.session
	b.session = nil
	b.opening = false
	b.pre = nil
	b.text.Reset()
	b.audioActive = false
	client := b.client
	b.mu.Unlock()
	if session != nil {
		token := session.Token()
		session.Close()
		if client != nil {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
				defer cancel()
				_ = client.Stop(ctx, token, "user")
			}()
		}
	}
	return nil
}

func (b *casaVoiceBackend) postFor(gen int, e event) {
	b.mu.Lock()
	current := gen == b.generation
	b.mu.Unlock()
	if current {
		b.post(e)
	}
}

func (b *casaVoiceBackend) pump(session *cv.WebRTC, gen int) {
	for {
		select {
		case <-session.Closed():
			return
		case pcm := <-session.PCM():
			data := make([]byte, 2*len(pcm))
			for i, sample := range pcm {
				binary.LittleEndian.PutUint16(data[2*i:], uint16(sample))
			}
			b.mu.Lock()
			b.audioActive = true
			b.mu.Unlock()
			b.postFor(gen, event{kind: evStreamAudio, audio: data})
		case raw := <-session.Events():
			b.event(gen, raw)
		}
	}
}

func (b *casaVoiceBackend) event(gen int, raw map[string]any) {
	kind, _ := raw["type"].(string)
	switch kind {
	case "conversation.item.input_audio_transcription.completed":
		text, _ := raw["transcript"].(string)
		b.postFor(gen, event{kind: evHeard, text: strings.TrimSpace(text)})
	case "response.created":
		b.mu.Lock()
		b.text.Reset()
		b.audioActive = false
		b.mu.Unlock()
	case "response.output_audio_transcript.delta", "response.audio_transcript.delta":
		delta, _ := raw["delta"].(string)
		b.mu.Lock()
		b.text.WriteString(delta)
		b.mu.Unlock()
	case "response.output_audio_transcript.done", "response.audio_transcript.done":
		text, _ := raw["transcript"].(string)
		b.mu.Lock()
		b.text.Reset()
		b.text.WriteString(text)
		b.mu.Unlock()
	case "input_audio_buffer.speech_started", "output_audio_buffer.cleared":
		b.mu.Lock()
		active := b.audioActive
		b.audioActive = false
		b.mu.Unlock()
		if active {
			b.postFor(gen, event{kind: evStreamEnd})
		}
	case "response.done":
		response, _ := raw["response"].(map[string]any)
		if responseCalls(response) {
			return
		}
		b.mu.Lock()
		said := strings.TrimSpace(b.text.String())
		b.text.Reset()
		active := b.audioActive
		b.audioActive = false
		b.mu.Unlock()
		if said != "" {
			b.postFor(gen, event{kind: evReplyText, text: said, spoken: active})
		}
		if active {
			b.postFor(gen, event{kind: evStreamEnd})
		}
		b.postFor(gen, event{kind: evRunEnd})
	case "transport.closed":
		b.postFor(gen, event{kind: evRunEnd})
	case "error":
		b.postFor(gen, event{kind: evError, code: "casa-voice-realtime", msg: "Casa Voice Realtime ha chiuso la sessione."})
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

func (b *casaVoiceBackend) telemetry() map[string]any {
	privacy := "disabled"
	if muted, err := mute.Get().Muted(); err != nil {
		privacy = "unknown"
	} else if muted {
		privacy = "enabled"
	}
	b.mu.Lock()
	voiceState := "idle"
	if b.opening || b.session != nil {
		voiceState = "listening"
	}
	if b.audioActive {
		voiceState = "speaking"
	}
	b.mu.Unlock()
	playing, paused := media.Get().RemotePlaying()
	music := "stopped"
	if playing {
		music = "playing"
	}
	if paused {
		music = "paused"
	}
	volume := int(math.Round(float64(media.Get().Volume()) * 100 / media.VolumeSteps))
	return map[string]any{"privacy": privacy, "voice_state": voiceState, "music_state": music, "volume": volume, "max_volume": 100, "wake_word": "enabled"}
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
