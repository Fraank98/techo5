package casavoice

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type relayFixture struct {
	server *httptest.Server
	peer   chan *websocket.Conn
	ticks  chan time.Time
}

func newRelayFixture(t *testing.T) (*relayFixture, *Relay, *websocket.Conn) {
	t.Helper()
	f := &relayFixture{peer: make(chan *websocket.Conn, 1), ticks: make(chan time.Time)}
	f.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/satellite/v1/live" || req.Header.Get("X-Satellite-Id") != "cannoli" ||
			req.Header.Get("Authorization") != "Bearer synthetic_token_abcdefghijklmnopqrstuvwxyz" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		conn, err := (&websocket.Upgrader{}).Upgrade(w, req, nil)
		if err != nil {
			t.Error(err)
			return
		}
		f.peer <- conn
	}))
	client, err := NewClient(testSettings(f.server))
	if err != nil {
		t.Fatal(err)
	}
	r, err := dialRelay(context.Background(), client, RelayHello{Gate: "raw", Firmware: "test"}, func() (<-chan time.Time, func()) {
		return f.ticks, func() {}
	})
	if err != nil {
		t.Fatal(err)
	}
	peer := <-f.peer
	t.Cleanup(func() { r.Close(); peer.Close(); f.server.Close() })
	return f, r, peer
}

func readMessage(t *testing.T, peer *websocket.Conn) (int, []byte) {
	t.Helper()
	peer.SetReadDeadline(time.Now().Add(5 * time.Second))
	kind, data, err := peer.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	return kind, data
}

func waitClosed(t *testing.T, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
	}
}

func TestRelayOpensOnReady(t *testing.T) {
	_, r, peer := newRelayFixture(t)
	kind, data := readMessage(t, peer)
	var hello map[string]any
	if kind != websocket.TextMessage || json.Unmarshal(data, &hello) != nil ||
		!reflect.DeepEqual(hello, map[string]any{"type": "hello", "version": float64(1), "sample_rate": float64(16000), "gate": "raw", "firmware": "test"}) {
		t.Fatalf("hello %s", data)
	}
	select {
	case <-r.Opened():
		t.Fatal("opened before ready")
	default:
	}
	if r.Token() != "" {
		t.Fatal("token before ready")
	}
	if err := peer.WriteMessage(websocket.TextMessage, []byte(`{"type":"ready","session":"abc"}`)); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, r.Opened())
	if r.Token() != "abc" {
		t.Fatal("wrong session")
	}
}

func TestRelayPacesFramesAtTwentyMilliseconds(t *testing.T) {
	f, r, peer := newRelayFixture(t)
	readMessage(t, peer)
	samples := make([]int16, 640)
	for i := range samples {
		samples[i] = int16(i - 320)
	}
	if err := r.SendPCM16(samples[:500]); err != nil {
		t.Fatal(err)
	}
	r.sendMu.Lock()
	queued, pending := len(r.queue), len(r.pending)
	r.sendMu.Unlock()
	if queued != 1 || pending != 180 {
		t.Fatalf("before ticks: queued %d, pending %d", queued, pending)
	}
	if err := r.SendPCM16(samples[500:]); err != nil {
		t.Fatal(err)
	}
	for frame := 0; frame < 2; frame++ {
		f.ticks <- time.Time{}
		kind, data := readMessage(t, peer)
		if kind != websocket.BinaryMessage || len(data) != 640 {
			t.Fatalf("frame type=%d bytes=%d", kind, len(data))
		}
		for i := 0; i < 320; i++ {
			if int16(binary.LittleEndian.Uint16(data[2*i:])) != samples[frame*320+i] {
				t.Fatalf("sample %d", i)
			}
		}
	}
}

func TestRelayTurnsACloseIntoTransportClosed(t *testing.T) {
	_, r, peer := newRelayFixture(t)
	readMessage(t, peer)
	peer.Close()
	waitClosed(t, r.Closed())
	select {
	case event := <-r.Events():
		if event["type"] != "transport.closed" {
			t.Fatalf("event %v", event)
		}
	default:
		t.Fatal("no close event")
	}
	select {
	case event := <-r.Events():
		t.Fatalf("extra event %v", event)
	default:
	}
}

func TestRelayRefusesBeyondTheQueueLimit(t *testing.T) {
	_, r, peer := newRelayFixture(t)
	readMessage(t, peer)
	if err := r.SendPCM16(make([]int16, 600*320)); err != nil {
		t.Fatal(err)
	}
	if err := r.SendPCM16(make([]int16, 320)); err == nil || err.Error() != "casa voice: buffered audio limit exceeded" {
		t.Fatalf("got %v", err)
	}
}

func TestRelaySendsStopOnClose(t *testing.T) {
	_, r, peer := newRelayFixture(t)
	readMessage(t, peer)
	r.Close()
	r.Close()
	kind, data := readMessage(t, peer)
	var stop map[string]string
	if kind != websocket.TextMessage || json.Unmarshal(data, &stop) != nil || !reflect.DeepEqual(stop, map[string]string{"type": "stop", "reason": "user"}) {
		t.Fatalf("stop %s", data)
	}
}

func TestRelayDeliversAudioAndEvents(t *testing.T) {
	_, r, peer := newRelayFixture(t)
	readMessage(t, peer)
	for _, m := range []struct {
		kind int
		data string
	}{{websocket.TextMessage, "not json"}, {websocket.TextMessage, `{"type":"response.created"}`}, {websocket.BinaryMessage, "\x01\x00\xff\xff"}} {
		if err := peer.WriteMessage(m.kind, []byte(m.data)); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case e := <-r.Events():
		if e["type"] != "response.created" {
			t.Fatalf("event %v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("missing event")
	}
	select {
	case pcm := <-r.PCM():
		if !reflect.DeepEqual(pcm, []int16{1, -1}) {
			t.Fatalf("pcm %v", pcm)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("missing audio")
	}
	if r.dropped.Load() != 1 {
		t.Fatal("invalid text not counted")
	}
	if err := peer.WriteMessage(websocket.BinaryMessage, []byte{1}); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, r.Closed())
}

func TestRelayRefusesAWrongCertificatePin(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	cfg := testSettings(server)
	cfg.CertificateSHA256 = strings.Repeat("0", 64)
	client, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DialRelay(context.Background(), client, RelayHello{}); err == nil {
		t.Fatal("wrong pin accepted")
	}
}

func TestClientDialRefusesAnUnlistedPath(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }))
	defer server.Close()
	client, err := NewClient(testSettings(server))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Dial(context.Background(), "../other"); err == nil {
		t.Fatal("unlisted path accepted")
	}
}

func TestRelayCloseWithoutReadyAndCancelledDial(t *testing.T) {
	_, r, peer := newRelayFixture(t)
	readMessage(t, peer)
	select {
	case <-r.Opened():
		t.Fatal("opened without ready")
	default:
	}
	r.Close()
	waitClosed(t, r.Closed())
	waitClosed(t, r.sendDone)
	waitClosed(t, r.readDone)
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	client, err := NewClient(testSettings(server))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := DialRelay(ctx, client, RelayHello{}); err == nil {
		t.Fatal("cancelled dial succeeded")
	}
}

func TestRelayCloseWhileWriterIsBlocked(t *testing.T) {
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
	client, err := NewClient(testSettings(server))
	if err != nil {
		t.Fatal(err)
	}
	var wire *blockedRelayConn
	client.http.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		wire = &blockedRelayConn{Conn: conn, entered: make(chan struct{}), closed: make(chan struct{})}
		return wire, nil
	}
	ticks := make(chan time.Time)
	r, err := dialRelay(context.Background(), client, RelayHello{}, func() (<-chan time.Time, func()) { return ticks, func() {} })
	if err != nil {
		t.Fatal(err)
	}
	peer := <-peers
	defer peer.Close()
	readMessage(t, peer)
	wire.block.Store(true)
	if err := r.SendPCM16(make([]int16, 320)); err != nil {
		t.Fatal(err)
	}
	ticks <- time.Time{}
	waitClosed(t, wire.entered)
	closed := make(chan struct{})
	go func() { r.Close(); r.Close(); close(closed) }()
	waitClosed(t, closed)
	waitClosed(t, r.sendDone)
	waitClosed(t, r.readDone)
}

func TestRelayCloseWithFullEventBuffer(t *testing.T) {
	_, r, peer := newRelayFixture(t)
	readMessage(t, peer)
	for i := 0; i < 64; i++ {
		r.events <- map[string]any{"type": "response.created"}
	}
	r.Close()
	waitClosed(t, r.Closed())
	for i := 0; i < 64; i++ {
		if event := <-r.Events(); event["type"] != "response.created" {
			t.Fatalf("event %d: %v", i, event)
		}
	}
	if event := <-r.Events(); event["type"] != "transport.closed" {
		t.Fatalf("terminal event: %v", event)
	}
	waitClosed(t, r.sendDone)
	waitClosed(t, r.readDone)
}

func TestRelayForwardsEventsUnderBackpressure(t *testing.T) {
	f, r, peer := newRelayFixture(t)
	readMessage(t, peer)
	for i := 0; i < 64; i++ {
		r.events <- map[string]any{"type": "response.created"}
	}
	if err := peer.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.done"}`)); err != nil {
		t.Fatal(err)
	}
	if err := peer.WriteMessage(websocket.TextMessage, []byte(`{"type":"ready","session":"abc"}`)); err != nil {
		t.Fatal(err)
	}
	<-r.Events()
	f.ticks <- time.Time{}
	waitClosed(t, r.Opened())
	for i := 0; i < 63; i++ {
		<-r.Events()
	}
	if event := <-r.Events(); event["type"] != "response.done" {
		t.Fatalf("event lost under backpressure: %v", event)
	}
	if r.dropped.Load() != 0 {
		t.Fatal("valid event counted as dropped")
	}
}

type blockedRelayConn struct {
	net.Conn
	block                atomic.Bool
	entered, closed      chan struct{}
	enterOnce, closeOnce sync.Once
}

func (c *blockedRelayConn) Write(p []byte) (int, error) {
	if c.block.Load() {
		c.enterOnce.Do(func() { close(c.entered) })
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

func (c *blockedRelayConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}
