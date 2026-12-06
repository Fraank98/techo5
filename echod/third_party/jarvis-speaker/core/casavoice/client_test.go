package casavoice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func testSettings(server *httptest.Server) Config {
	sum := sha256.Sum256(server.Certificate().Raw)
	return Config{URL: server.URL, DeviceID: "cannoli", Token: "synthetic_token_abcdefghijklmnopqrstuvwxyz", CertificateSHA256: hex.EncodeToString(sum[:])}
}

func TestClientPinningAndProtocol(t *testing.T) {
	var stopped, acknowledged bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Satellite-Id") != "cannoli" || r.Header.Get("Authorization") != "Bearer synthetic_token_abcdefghijklmnopqrstuvwxyz" {
			http.Error(w, "unauthorized", 401)
			return
		}
		switch r.URL.Path {
		case "/satellite/v1/heartbeat":
			commands := []map[string]any{{"id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "action": "volume", "arguments": map[string]any{"value": 20}}}
			_ = json.NewEncoder(w).Encode(map[string]any{"commands": commands})
		case "/satellite/v1/session":
			if r.Header.Get("X-Jarvis-Opening-Audio") != "omit" {
				t.Error("buffered opening not omitted")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"sdp": "answer", "session_token": "synthetic_session"})
		case "/satellite/v1/stop":
			stopped = true
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/satellite/v1/ack":
			acknowledged = true
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/satellite/v1/first-turn-presence":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/satellite/v1/first-turn-transcript":
			_ = json.NewEncoder(w).Encode(map[string]any{"text": "che ore sono?", "clock": map[string]any{"matched": true, "speech": "Sono le cinque."}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := NewClient(testSettings(server))
	if err != nil {
		t.Fatal(err)
	}
	commands, err := client.Heartbeat(context.Background(), map[string]any{"privacy": "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	if len(commands) != 1 || commands[0].Action != "volume" {
		t.Fatalf("commands %+v", commands)
	}
	session, err := client.Session(context.Background(), "offer", true)
	if err != nil {
		t.Fatal(err)
	}
	if session.SDP != "answer" || session.Token != "synthetic_session" {
		t.Fatalf("session %+v", session)
	}
	if err := client.Ack(context.Background(), commands[0].ID, true, ""); err != nil {
		t.Fatal(err)
	}
	if err := client.Presence(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	transcript, err := client.Transcribe(context.Background(), make([]byte, 320))
	if err != nil {
		t.Fatal(err)
	}
	if transcript.Text != "che ore sono?" || transcript.Clock["matched"] != true {
		t.Fatalf("transcript %+v", transcript)
	}
	if err := client.Stop(context.Background(), session.Token, "user"); err != nil {
		t.Fatal(err)
	}
	if !stopped || !acknowledged {
		t.Fatal("stop or ack missing")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClientDoesNotAssertTheGlobalTransport(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	previous := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, fmt.Errorf("unexpected") })
	defer func() { http.DefaultTransport = previous }()
	if _, err := NewClient(testSettings(server)); err != nil {
		t.Fatal(err)
	}
}

func TestClientRejectsWrongCertificate(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	settings := testSettings(server)
	settings.CertificateSHA256 = strings.Repeat("0", 64)
	client, err := NewClient(settings)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Heartbeat(context.Background(), map[string]any{}); err == nil {
		t.Fatal("wrong pin accepted")
	}
}
