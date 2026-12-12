package casavoice

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type gatedWire struct {
	net.Conn
	hold                     atomic.Bool
	deadline                 atomic.Int64
	deadlineChanged          chan struct{}
	entered, release, closed chan struct{}
	closeOnce                sync.Once
}

func (c *gatedWire) Write(p []byte) (int, error) {
	if c.hold.CompareAndSwap(true, false) {
		close(c.entered)
		for {
			var timeout <-chan time.Time
			var timer *time.Timer
			if deadline := c.deadline.Load(); deadline != 0 {
				timer = time.NewTimer(time.Until(time.Unix(0, deadline)))
				timeout = timer.C
			}
			select {
			case <-c.release:
				if timer != nil {
					timer.Stop()
				}
				return c.Conn.Write(p)
			case <-c.closed:
				if timer != nil {
					timer.Stop()
				}
				return 0, net.ErrClosed
			case <-timeout:
				return 0, os.ErrDeadlineExceeded
			case <-c.deadlineChanged:
				if timer != nil {
					timer.Stop()
				}
			}
		}
	}
	return c.Conn.Write(p)
}

func (c *gatedWire) SetWriteDeadline(deadline time.Time) error {
	value := int64(0)
	if !deadline.IsZero() {
		value = deadline.UnixNano()
	}
	c.deadline.Store(value)
	select {
	case c.deadlineChanged <- struct{}{}:
	default:
	}
	return c.Conn.SetWriteDeadline(deadline)
}

func (c *gatedWire) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func blockedRelayFixture(t *testing.T) (*Relay, *websocket.Conn, chan time.Time, *gatedWire) {
	t.Helper()
	peers := make(chan *websocket.Conn, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, req, nil)
		if err != nil {
			t.Error(err)
			return
		}
		peers <- conn
	}))
	client, err := NewClient(testSettings(server))
	if err != nil {
		t.Fatal(err)
	}
	var wire *gatedWire
	client.http.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		wire = &gatedWire{Conn: conn, entered: make(chan struct{}), release: make(chan struct{}), closed: make(chan struct{}), deadlineChanged: make(chan struct{}, 1)}
		return wire, nil
	}
	ticks := make(chan time.Time)
	relay, err := dialRelay(context.Background(), client, RelayHello{Gate: "raw", Firmware: "test"}, func() (<-chan time.Time, func()) { return ticks, func() {} })
	if err != nil {
		t.Fatal(err)
	}
	peer := <-peers
	readMessage(t, peer)
	t.Cleanup(func() { relay.Close(); peer.Close(); server.Close() })
	return relay, peer, ticks, wire
}

func TestRelayStopFollowsTemporarilyBlockedPCM(t *testing.T) {
	relay, peer, ticks, wire := blockedRelayFixture(t)
	wire.hold.Store(true)
	if err := relay.SendPCM16(make([]int16, 640)); err != nil {
		t.Fatal(err)
	}
	ticks <- time.Time{}
	waitClosed(t, wire.entered)
	finished := make(chan struct{})
	go func() { relay.Close(); close(finished) }()
	waitClosed(t, relay.closing)
	close(wire.release)
	kind, data := readMessage(t, peer)
	if kind != websocket.BinaryMessage || len(data) != 640 {
		t.Fatalf("first message: type %d length %d", kind, len(data))
	}
	kind, data = readMessage(t, peer)
	var stop map[string]string
	if kind != websocket.TextMessage || json.Unmarshal(data, &stop) != nil || stop["type"] != "stop" || stop["reason"] != "user" {
		t.Fatalf("stop message: %s", data)
	}
	waitClosed(t, finished)
	waitClosed(t, relay.sendDone)
	waitClosed(t, relay.readDone)
	if _, _, err := peer.ReadMessage(); err == nil {
		t.Fatal("socket stayed open after stop")
	}
}

func TestRelayPermanentlyBlockedWriteReportsStopFailure(t *testing.T) {
	relay, _, ticks, wire := blockedRelayFixture(t)
	wire.hold.Store(true)
	if err := relay.SendPCM16(make([]int16, 320)); err != nil {
		t.Fatal(err)
	}
	ticks <- time.Time{}
	waitClosed(t, wire.entered)
	finished := make(chan struct{})
	go func() { relay.Close(); close(finished) }()
	waitClosed(t, finished)
	waitClosed(t, relay.sendDone)
	waitClosed(t, relay.readDone)
	event := <-relay.Events()
	if event["type"] != "transport.closed" || event["reason"] != "stop_failed" {
		t.Fatalf("terminal event: %v", event)
	}
}

func TestRelayPermanentlyBlockedStopWriteIsBounded(t *testing.T) {
	relay, _, _, wire := blockedRelayFixture(t)
	defer close(wire.release)
	wire.hold.Store(true)
	finished := make(chan struct{})
	go func() { relay.Close(); close(finished) }()
	waitClosed(t, wire.entered)
	waitClosed(t, finished)
	waitClosed(t, relay.sendDone)
	waitClosed(t, relay.readDone)
	event := <-relay.Events()
	if event["type"] != "transport.closed" || event["reason"] != "stop_failed" {
		t.Fatalf("terminal event: %v", event)
	}
}
