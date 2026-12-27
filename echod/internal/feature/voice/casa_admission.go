package voice

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	cv "github.com/Fraank98/jarvis-speaker/core/casavoice"
	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/layout"
)

// Only the regular poll can prepare a wake. An extra speculative poll would
// also deliver commands, including start_conversation, on a rejected word.
type liveAdmission struct {
	client            *cv.Client
	started, finished time.Time
}

func (b *casaVoiceBackend) clientFor(settings config.CasaVoice) (*cv.Client, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.client != nil && b.clientKey == settings {
		return b.client, nil
	}
	client, err := cv.NewClient(cv.Config{URL: settings.URL, DeviceID: settings.DeviceID,
		Token: settings.Token, CertificateSHA256: settings.CertificateSHA256})
	if err != nil {
		return nil, err
	}
	b.client, b.clientKey = client, settings
	return client, nil
}

func (b *casaVoiceBackend) heartbeatLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
			b.pollHeartbeat(ctx)
		}
	}
}

func (b *casaVoiceBackend) pollHeartbeat(ctx context.Context) {
	b.mu.Lock()
	gen := b.generation
	b.prepared = nil
	b.mu.Unlock()
	settings := config.Get().CasaVoice
	if !settings.Ready() {
		return
	}
	client, err := b.clientFor(settings)
	if err != nil {
		return
	}
	started := time.Now()
	eligible, err := b.beat(ctx, client)
	if err != nil || !eligible || !settings.Live.Enabled {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if gen == b.generation && b.client == client && ctx.Err() == nil {
		b.prepared = &liveAdmission{client, started, time.Now()}
	}
}

func (b *casaVoiceBackend) beat(ctx context.Context, client *cv.Client) (bool, error) {
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	state := b.telemetry()
	commands, err := client.Heartbeat(check, state)
	if err != nil {
		return false, err
	}
	for _, command := range commands {
		b.command(client, command)
	}
	return len(commands) == 0 && state["privacy"] == "disabled" && state["voice_state"] == "idle", nil
}

// The wake time includes the V6 lookback. Only take a completed poll inside
// this utterance, never wait on one or hand it to another start. Stop runs
// immediately, whereas this closure may still be in the audio send queue.
func (b *casaVoiceBackend) queuedStart(n nextTurn) func() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.generation++
	gen, prep := b.generation, b.prepared
	b.prepared = nil
	if !n.woke || n.confirmed || n.followUp || n.at.IsZero() || prep == nil ||
		prep.started.Before(n.at) || prep.finished.After(n.at.Add(n.waited)) {
		prep = nil
	}
	return func() error { return b.startFrom(gen, prep) }
}

func (b *casaVoiceBackend) Start(string) error {
	return b.queuedStart(nextTurn{})()
}

func (b *casaVoiceBackend) startFrom(gen uint64, prep *liveAdmission) error {
	b.mu.Lock()
	current := gen == b.generation
	b.mu.Unlock()
	if !current {
		return nil
	}
	settings := config.Get().CasaVoice
	if !settings.Ready() {
		return fmt.Errorf("casa voice is not configured")
	}
	client, err := b.clientFor(settings)
	if err != nil {
		b.post(event{kind: evError, code: "casa-voice-open", msg: err.Error()})
		return nil
	}
	var relayClient *cv.Client
	gate := "gate"
	mode := gateConfirm
	if settings.Live.Enabled {
		var ok bool
		mode, ok = parseGateMode(settings.Live.Gate)
		if ok {
			gate = settings.Live.Gate
		}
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
	} else if _, err := b.beat(context.Background(), client); err != nil {
		b.post(event{kind: evError, code: "casa-voice-open", msg: err.Error()})
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if gen != b.generation {
		return nil
	}
	b.generation++
	b.prepared = nil
	b.over.setMode(mode)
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
			var prepared time.Duration
			if prep != nil && prep.client == client && start.Sub(prep.started) <= time.Second {
				if muted, err := b.muted(); err != nil || muted {
					return nil, fmt.Errorf("casa voice: microphone unavailable")
				}
				prepared = prep.finished.Sub(prep.started)
			} else if _, err := b.beat(ctx, client); err != nil {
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
			// The switch can change during the heartbeat or TLS handshake.
			// Engine may enqueue the captured prefix as soon as we return.
			if muted, err := b.muted(); err != nil || muted {
				session.Stop("privacy")
				return nil, fmt.Errorf("casa voice: microphone unavailable")
			}
			go func() {
				select {
				case <-session.Opened():
					slog.Info("casa voice: live ready", "prepared_ms", prepared.Milliseconds(),
						"admit_ms", admitted.Sub(start).Milliseconds(),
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
