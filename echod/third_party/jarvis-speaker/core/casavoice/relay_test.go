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
	return relayFixtureWithClient(t, nil)
}

func relayFixtureWithClient(t *testing.T, setup func(*Client)) (*relayFixture, *Relay, *websocket.Conn) {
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
	if setup != nil {
		setup(client)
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

type rejectedOpening struct{ *Relay }

func (r rejectedOpening) BufferOpeningPCM(samples []int16) error { return r.SendPCM16(samples) }

func TestOtherDeviceBeforePrefixEndsWithoutAudioError(t *testing.T) {
	_, relay, peer := newRelayFixture(t)
	readMessage(t, peer)
	if err := peer.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(1000, "other_device")); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, relay.Closed())
	events := make(chan EngineEvent, 4)
	engine := NewEngine(func(ev EngineEvent) {
		if ev.Kind == EventRunEnd || ev.Kind == EventError || ev.Kind == EventStop {
			events <- ev
		}
	})
	engine.Start(nil, func(context.Context) (RealtimeSession, error) {
		return rejectedOpening{relay}, nil
	}, make([]int16, 320), false)
	for _, kind := range []string{EventRunEnd, EventStop} {
		select {
		case ev := <-events:
			if ev.Kind != kind || ev.Reason != "other_device" {
				t.Fatalf("want %s for other_device, got %+v", kind, ev)
			}
		case <-time.After(time.Second):
			t.Fatalf("missing %s after rejection", kind)
		}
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
		if got := r.Queued(); got != 1-frame {
			t.Fatalf("tick %d left %d frames queued", frame+1, got)
		}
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

func TestRelayReportsTheFramesStillQueued(t *testing.T) {
	f, r, peer := newRelayFixture(t)
	readMessage(t, peer)
	if r.Queued() != 0 {
		t.Fatalf("queued %d before any audio", r.Queued())
	}
	if err := r.SendPCM16(make([]int16, 3*320+100)); err != nil {
		t.Fatal(err)
	}
	if r.Queued() != 3 {
		t.Fatalf("queued %d, want the three whole frames", r.Queued())
	}
	f.ticks <- time.Time{}
	readMessage(t, peer)
	if r.Queued() != 2 {
		t.Fatalf("queued %d after one frame left", r.Queued())
	}
}

func TestRelayCatchesUpInOrder(t *testing.T) {
	f, r, peer := newRelayFixture(t)
	readMessage(t, peer)
	enqueue := func(first, count int) {
		pcm := make([]int16, count*320)
		for i := range pcm {
			pcm[i] = int16(first + i/320)
		}
		if err := r.SendPCM16(pcm); err != nil {
			t.Fatal(err)
		}
	}
	enqueue(0, 10)
	next := 0
	for tick, count := range []int{4, 4, 2, 1, 1} {
		if tick == 1 {
			enqueue(10, 2) // live input joins the tail, behind the remaining six
		}
		f.ticks <- time.Time{}
		for range count {
			kind, pcm := readMessage(t, peer)
			if kind != websocket.BinaryMessage || len(pcm) != 640 || int(binary.LittleEndian.Uint16(pcm)) != next {
				t.Fatalf("tick %d: expected PCM frame %d", tick+1, next)
			}
			next++
		}
		want := 12 - next
		if tick == 0 {
			want -= 2
		}
		if got := r.Queued(); got != want {
			t.Fatalf("tick %d: queued %d, want %d", tick+1, got, want)
		}
	}
}

// Hold the writer after its first PCM has actually reached the wire.
type pauseAfterWrite struct {
	net.Conn
	armed   atomic.Bool
	release chan struct{}
}

func (c *pauseAfterWrite) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if c.armed.Swap(false) {
		<-c.release
	}
	return n, err
}

func TestRelayCloseDuringCatchUp(t *testing.T) {
	var wire *pauseAfterWrite
	f, r, peer := relayFixtureWithClient(t, func(client *Client) {
		client.http.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			wire = &pauseAfterWrite{Conn: conn, release: make(chan struct{})}
			return wire, nil
		}
	})
	readMessage(t, peer)
	resume := sync.OnceFunc(func() { close(wire.release) })
	defer resume()
	wire.armed.Store(true)
	if err := r.SendPCM16(make([]int16, 8*320)); err != nil {
		t.Fatal(err)
	}
	f.ticks <- time.Time{}
	if kind, _ := readMessage(t, peer); kind != websocket.BinaryMessage {
		t.Fatal("expected first PCM")
	}
	go r.Close()
	waitClosed(t, r.closing)
	resume()
	kind, data := readMessage(t, peer)
	var stop map[string]string
	if kind != websocket.TextMessage || json.Unmarshal(data, &stop) != nil || stop["type"] != "stop" || stop["reason"] != "user" {
		t.Fatalf("expected stop immediately after first PCM, got %s", data)
	}
	waitClosed(t, r.sendDone)
	waitClosed(t, r.Closed())
	if _, _, err := peer.ReadMessage(); err == nil {
		t.Fatal("message after stop")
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

func TestRelayStopSendsTheReasonItWasGiven(t *testing.T) {
	// A privacy stop must not read as "user": only the latter flushes the buffered uplink.
	for given, want := range map[string]string{"privacy": "privacy", "idle": "idle", "client_error": "client_error", "user": "user", "": "client_error", "hangup": "client_error"} {
		_, r, peer := newRelayFixture(t)
		readMessage(t, peer)
		r.Stop(given)
		r.Close()
		kind, data := readMessage(t, peer)
		var stop map[string]string
		if kind != websocket.TextMessage || json.Unmarshal(data, &stop) != nil || !reflect.DeepEqual(stop, map[string]string{"type": "stop", "reason": want}) {
			t.Fatalf("Stop(%q) sent %s, want reason %q", given, data, want)
		}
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
