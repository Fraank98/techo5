package casavoice

import (
	"encoding/binary"
	"encoding/json"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestRelayOverflowRejectsWholeCallOnWire(t *testing.T) {
	f, relay, peer := newRelayFixture(t)
	readMessage(t, peer)
	accepted := make([]int16, 599*320+100)
	for i := range accepted {
		accepted[i] = 111
	}
	if err := relay.SendPCM16(accepted); err != nil {
		t.Fatal(err)
	}
	rejected := make([]int16, 640)
	for i := range rejected {
		rejected[i] = 222
	}
	if err := relay.SendPCM16(rejected); err == nil || err.Error() != "casa voice: buffered audio limit exceeded" {
		t.Fatalf("overflow error: %v", err)
	}
	for frame := 0; frame < 599; frame++ {
		f.ticks <- time.Time{}
		kind, data := readMessage(t, peer)
		if kind != websocket.BinaryMessage || len(data) != 640 {
			t.Fatalf("frame %d malformed", frame)
		}
		for i := 0; i < 320; i++ {
			if int16(binary.LittleEndian.Uint16(data[i*2:])) != 111 {
				t.Fatalf("accepted frame %d sample %d changed", frame, i)
			}
		}
	}
	tail := make([]int16, 220)
	for i := range tail {
		tail[i] = 333
	}
	if err := relay.SendPCM16(tail); err != nil {
		t.Fatal(err)
	}
	f.ticks <- time.Time{}
	_, data := readMessage(t, peer)
	if len(data) != 640 {
		t.Fatalf("final frame bytes %d", len(data))
	}
	for i := 0; i < 320; i++ {
		want := int16(111)
		if i >= 100 {
			want = 333
		}
		if got := int16(binary.LittleEndian.Uint16(data[2*i:])); got != want {
			t.Fatalf("final sample %d = %d, want %d", i, got, want)
		}
	}
}

func TestRelayEventOverloadTerminatesWithoutConsumerOrTicks(t *testing.T) {
	_, relay, peer := newRelayFixture(t)
	readMessage(t, peer)
	for i := 0; i < 66; i++ {
		msg, err := json.Marshal(map[string]any{"type": "response.created", "sequence": i})
		if err != nil {
			t.Fatal(err)
		}
		if err := peer.WriteMessage(websocket.TextMessage, msg); err != nil {
			t.Fatal(err)
		}
	}
	waitClosed(t, relay.Closed())
	waitClosed(t, relay.sendDone)
	waitClosed(t, relay.readDone)
	for i := 0; i < 65; i++ {
		event := <-relay.Events()
		if event["type"] != "response.created" || event["sequence"] != float64(i) {
			t.Fatalf("event %d: %v", i, event)
		}
	}
	event := <-relay.Events()
	if event["type"] != "transport.closed" || event["reason"] != "event_overflow" {
		t.Fatalf("terminal event: %v", event)
	}
	select {
	case event := <-relay.Events():
		t.Fatalf("extra event: %v", event)
	default:
	}
}

func TestRelayPeerCloseWithUndrainedEvents(t *testing.T) {
	_, relay, peer := newRelayFixture(t)
	readMessage(t, peer)
	for i := 0; i < 65; i++ {
		msg, err := json.Marshal(map[string]any{"type": "response.created", "sequence": i})
		if err != nil {
			t.Fatal(err)
		}
		if err := peer.WriteMessage(websocket.TextMessage, msg); err != nil {
			t.Fatal(err)
		}
	}
	peer.Close()
	waitClosed(t, relay.Closed())
	waitClosed(t, relay.sendDone)
	waitClosed(t, relay.readDone)
	for i := 0; i < 65; i++ {
		event := <-relay.Events()
		if event["type"] != "response.created" || event["sequence"] != float64(i) {
			t.Fatalf("event %d: %v", i, event)
		}
	}
	if event := <-relay.Events(); event["type"] != "transport.closed" {
		t.Fatalf("terminal event: %v", event)
	}
	select {
	case event := <-relay.Events():
		t.Fatalf("extra event: %v", event)
	default:
	}
}
