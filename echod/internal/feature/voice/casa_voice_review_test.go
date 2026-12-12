package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	cv "github.com/Fraank98/jarvis-speaker/core/casavoice"
	"github.com/gorilla/websocket"
)

func TestRelayOverloadEndsTheRealEngineTurn(t *testing.T) {
	peers := make(chan *websocket.Conn, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, req, nil)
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
	defer relay.Close()
	peer := awaitValue(t, peers)
	defer peer.Close()
	if _, _, err := peer.ReadMessage(); err != nil {
		t.Fatal(err)
	}
	if err := peer.WriteMessage(websocket.TextMessage, []byte(`{"type":"ready","session":"fixture"}`)); err != nil {
		t.Fatal(err)
	}
	awaitValue(t, relay.Opened())
	entered, release, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var blockOnce, releaseOnce, endOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	engine := cv.NewEngine(func(event cv.EngineEvent) {
		if event.Kind == cv.EventState && event.State == "thinking" {
			blockOnce.Do(func() { close(entered); <-release })
		}
		if event.Kind == cv.EventRunEnd {
			endOnce.Do(func() { close(ended) })
		}
	})
	if !engine.Start(nil, func(context.Context) (cv.RealtimeSession, error) { return engineRelay(relay), nil }, nil, false) {
		t.Fatal("engine did not start")
	}
	if err := peer.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created"}`)); err != nil {
		t.Fatal(err)
	}
	awaitValue(t, entered)
	for i := 0; i < 80; i++ {
		if err := peer.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created"}`)); err != nil {
			break
		}
	}
	awaitValue(t, relay.Closed())
	releaseOnce.Do(func() { close(release) })
	awaitValue(t, ended)
	engine.Stop("test")
}
