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
	b := &casaVoiceBackend{post: func(e event) { events <- e }}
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
