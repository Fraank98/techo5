package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	cv "github.com/Fraank98/jarvis-speaker/core/casavoice"
	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/gorilla/websocket"
)

type admissionTrial struct {
	backend *casaVoiceBackend
	polls   atomic.Int32
	dialed  chan time.Time
	events  chan event
}

func trialAdmission(t *testing.T, respond func(http.ResponseWriter, int32)) *admissionTrial {
	t.Helper()
	b, events := liveBackend()
	a := &admissionTrial{backend: b, dialed: make(chan time.Time, 2), events: events}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/satellite/v1/heartbeat" {
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		respond(w, a.polls.Add(1))
	}))
	t.Cleanup(server.Close)
	pin := sha256.Sum256(server.Certificate().Raw)
	liveTestConfig(t, config.CasaVoice{URL: server.URL, DeviceID: "test", Token: strings.Repeat("x", 32),
		CertificateSHA256: hex.EncodeToString(pin[:]), Live: config.CasaVoiceLive{Enabled: true}})
	b.dialRelay = func(ctx context.Context, _ *cv.Client, _ cv.RelayHello) (cv.RealtimeSession, error) {
		a.dialed <- time.Now()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	t.Cleanup(func() {
		b.engine.Stop("test")
		liveTestConfig(t, config.CasaVoice{})
	})
	return a
}

func TestLiveAdmissionOverlapsWakeAndIsConsumedOnce(t *testing.T) {
	c := idleTurn(t)
	a := trialAdmission(t, func(w http.ResponseWriter, _ int32) {
		<-time.After(40 * time.Millisecond) // synthetic heartbeat round trip
		_, _ = w.Write([]byte(`{"commands":[]}`))
	})
	if err := config.Set().Wake(0).Realtime(true); err != nil {
		t.Fatal(err)
	}
	c.casa = a.backend
	t.Cleanup(func() {
		c.handle(event{kind: evCancel})
		streams.Wait()
	})
	heard := time.Now()
	c.casa.pollHeartbeat(t.Context())
	if c.casa.engine.VoiceState() != "idle" || len(a.dialed) != 0 || len(a.events) != 0 {
		t.Fatal("heartbeat alone opened a session or produced feedback")
	}
	c.WokeAt(0, heard)
	c.handle(awaitValue(t, c.events))
	start := awaitValue(t, c.out)
	before := time.Now()
	if err := start(); err != nil {
		t.Fatal(err)
	}
	prepared := awaitValue(t, a.dialed).Sub(before)
	if got := a.polls.Load(); got != 1 {
		t.Fatalf("verified wake repeated its heartbeat: %d requests", got)
	}
	c.handle(event{kind: evCancel})
	streams.Wait()
	next := c.casa.queuedStart(nextTurn{woke: true, at: heard, waited: time.Since(heard)})
	before = time.Now()
	if err := next(); err != nil {
		t.Fatal(err)
	}
	cold := awaitValue(t, a.dialed).Sub(before)
	if got := a.polls.Load(); got != 2 {
		t.Fatalf("second wake did not get independent admission: %d requests", got)
	}
	t.Logf("synthetic_rtt_ms=40 prepared_to_dial_us=%d cold_to_dial_us=%d", prepared.Microseconds(), cold.Microseconds())
}

func TestLiveAdmissionDoesNotOpenRejectedWake(t *testing.T) {
	c := idleTurn(t)
	a := trialAdmission(t, func(w http.ResponseWriter, _ int32) {
		_, _ = w.Write([]byte(`{"commands":[]}`))
	})
	if err := config.Set().Wake(0).Realtime(true); err != nil {
		t.Fatal(err)
	}
	c.casa = a.backend
	at := time.Now()
	c.casa.pollHeartbeat(t.Context())
	c.enter(phaseListening)
	c.WokeAt(0, at)
	c.handle(awaitValue(t, c.events))
	if len(c.out) != 0 || c.casa.engine.VoiceState() != "idle" || len(a.dialed) != 0 || len(a.events) != 0 {
		t.Fatal("wake rejected while listening queued or opened a new session")
	}
}

func TestLiveAdmissionRejectsUnsafeReuse(t *testing.T) {
	for _, reason := range []string{"failed poll", "previous utterance", "late poll", "expired", "changed settings",
		"button", "confirmed elsewhere", "muted since poll", "unknown since poll"} {
		t.Run(reason, func(t *testing.T) {
			a := trialAdmission(t, func(w http.ResponseWriter, count int32) {
				if count > 1 || reason == "failed poll" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				_, _ = w.Write([]byte(`{"commands":[]}`))
			})
			n := nextTurn{woke: true, at: time.Now().Add(-2 * time.Second)}
			a.backend.pollHeartbeat(t.Context())
			n.waited = time.Since(n.at)
			want := int32(2)
			switch reason {
			case "muted since poll", "unknown since poll":
				want = 1 // The local check must refuse before any further network activity.
				a.backend.muted = func() (bool, error) { return true, nil }
				if reason == "unknown since poll" {
					a.backend.muted = func() (bool, error) { return false, context.DeadlineExceeded }
				}
			case "previous utterance":
				n.at = time.Now()
			case "late poll":
				n.waited = time.Second
			case "expired":
				if a.backend.prepared == nil {
					t.Fatal("idle heartbeat was not eligible")
				}
				a.backend.prepared.started = n.at
			case "changed settings":
				cfg := config.Get().CasaVoice
				cfg.Live.Gate = "raw"
				liveTestConfig(t, cfg)
			case "button":
				n.woke = false
			case "confirmed elsewhere":
				n.confirmed = true
			}
			if err := a.backend.queuedStart(n)(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-a.dialed:
				t.Fatal("relay dialed without fresh admission")
			case e := <-a.events:
				if e.kind != evError || e.code != "casa-voice-open" || a.polls.Load() != want {
					t.Fatalf("expected rejection after %d polls, kind=%v code=%s polls=%d", want, e.kind, e.code, a.polls.Load())
				}
			case <-time.After(3 * time.Second):
				t.Fatal("admission stalled")
			}
		})
	}
}

func TestLiveAdmissionStopInvalidatesQueuedWakeAndLatePoll(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	a := trialAdmission(t, func(w http.ResponseWriter, count int32) {
		if count == 1 {
			close(entered)
			<-release
		}
		_, _ = w.Write([]byte(`{"commands":[]}`))
	})
	b := a.backend
	at := time.Now()
	start := b.queuedStart(nextTurn{woke: true, at: at})
	done := make(chan struct{})
	go func() { b.pollHeartbeat(t.Context()); close(done) }()
	awaitValue(t, entered)
	err := b.Stop()
	close(release)
	awaitValue(t, done)
	if err != nil {
		t.Fatal(err)
	}
	if err := start(); err != nil {
		t.Fatal(err)
	}
	if b.engine.VoiceState() != "idle" {
		t.Fatal("canceled start reopened the engine")
	}
	if err := b.queuedStart(nextTurn{woke: true, at: at, waited: time.Since(at)})(); err != nil {
		t.Fatal(err)
	}
	awaitValue(t, a.dialed)
	if got := a.polls.Load(); got != 2 {
		t.Fatalf("late poll admitted a subsequent wake: %d requests", got)
	}
}

func TestPrivacyChangeDuringLiveDialSuppressesOpening(t *testing.T) {
	for _, mode := range []string{"ordinary", "prepared"} {
		for _, state := range []string{"muted", "unreadable"} {
			t.Run(mode+"/"+state, func(t *testing.T) {
				_, cfg, _ := liveMain(t)
				inDial := make(chan struct{})
				release := make(chan struct{})
				stop := make(chan string, 1)
				server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					close(inDial)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
					conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.Close()
					_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
					var hello, command map[string]any
					if err := conn.ReadJSON(&hello); err != nil || hello["type"] != "hello" {
						t.Error("missing hello")
						return
					}
					if err := conn.ReadJSON(&command); err != nil || command["type"] != "stop" {
						t.Error("expected privacy stop before any opening frame")
						return
					}
					reason, _ := command["reason"].(string)
					stop <- reason
				}))
				t.Cleanup(server.Close)
				pin := sha256.Sum256(server.Certificate().Raw)
				cfg.Live = config.CasaVoiceLive{Enabled: true, Gate: "raw", URL: server.URL,
					Token: strings.Repeat("b", 32), CertificateSHA256: hex.EncodeToString(pin[:])}
				liveTestConfig(t, cfg)
				defer liveTestConfig(t, config.CasaVoice{})
				b, _ := liveBackend()
				defer b.engine.Stop("test")
				var changed atomic.Bool
				b.muted = func() (bool, error) {
					if changed.Load() && state == "unreadable" {
						return false, errors.New("switch unavailable")
					}
					return changed.Load(), nil
				}
				at := time.Now()
				if mode == "prepared" {
					b.pollHeartbeat(t.Context())
					if b.prepared == nil {
						t.Fatal("no prepared admission")
					}
				}
				if err := b.queuedStart(nextTurn{woke: true, at: at, waited: time.Since(at)})(); err != nil {
					t.Fatal(err)
				}
				awaitValue(t, inDial)
				if err := b.Audio(encode(nil, frameAt(voiceLevel))); err != nil {
					t.Fatal(err)
				}
				changed.Store(true)
				close(release)
				if reason := awaitValue(t, stop); reason != "privacy" {
					t.Fatalf("stop reason %q", reason)
				}
			})
		}
	}
}

func TestLiveOpeningPCMReachesRelayBeforeReady(t *testing.T) {
	got := make(chan []byte, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		var hello map[string]any
		if err := conn.ReadJSON(&hello); err != nil || hello["type"] != "hello" {
			t.Error("missing hello")
			return
		}
		kind, data, err := conn.ReadMessage()
		if err != nil || kind != websocket.BinaryMessage {
			t.Error("missing opening PCM")
			return
		}
		got <- data
	}))
	defer server.Close()
	pin := sha256.Sum256(server.Certificate().Raw)
	client, err := cv.NewClient(cv.Config{URL: server.URL, DeviceID: "test", Token: strings.Repeat("x", 32), CertificateSHA256: hex.EncodeToString(pin[:])})
	if err != nil {
		t.Fatal(err)
	}
	relay, err := cv.DialRelay(t.Context(), client, cv.RelayHello{Gate: "raw", Firmware: "test"})
	if err != nil {
		t.Fatal(err)
	}
	s := engineRelay(relay)
	defer s.Close()
	frame := frameAt(voiceLevel)
	if err := s.BufferOpeningPCM(frame); err != nil {
		t.Fatal(err)
	}
	if string(awaitValue(t, got)) != string(encode(nil, frame)) {
		t.Fatal("changed opening PCM")
	}
	select {
	case <-s.Opened():
		t.Fatal("sending the opening reported ready")
	default:
	}
	s.Close()
	if err := s.BufferOpeningPCM(frame); err == nil {
		t.Fatal("closed relay did not report its send error")
	}
}
