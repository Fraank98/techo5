package casavoice

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// RelayCatchUp is the maximum number of queued 20 ms frames sent in one tick.
const RelayCatchUp = 4

const settledFrames = 2

type relayClosed string

func (relayClosed) Error() string { return "casa voice: session closed" }

type RelayHello struct {
	Gate, Firmware string
}

type Relay struct {
	conn                           *websocket.Conn
	queue                          chan []byte
	events                         chan map[string]any
	pcm                            chan []int16
	opened, done, closing          chan struct{}
	closedReason                   relayClosed // published by closing done
	closeOnce, openOnce, userClose sync.Once
	sendDone, readDone             chan struct{}
	sendMu, tokenMu                sync.Mutex
	eventMu                        sync.Mutex
	writeLock                      chan struct{}
	pending                        []int16
	token                          string
	dropped                        atomic.Uint64
	ticks                          <-chan time.Time
	stopTicks                      func()
}

func DialRelay(ctx context.Context, client *Client, hello RelayHello) (*Relay, error) {
	return dialRelay(ctx, client, hello, func() (<-chan time.Time, func()) {
		t := time.NewTicker(20 * time.Millisecond)
		return t.C, t.Stop
	})
}

func dialRelay(ctx context.Context, client *Client, hello RelayHello, ticker func() (<-chan time.Time, func())) (*Relay, error) {
	conn, err := client.Dial(ctx, "live")
	if err != nil {
		return nil, err
	}
	err = conn.WriteJSON(map[string]any{"type": "hello", "version": 1, "sample_rate": 16000, "gate": hello.Gate, "firmware": hello.Firmware})
	if err != nil {
		conn.Close()
		return nil, err
	}
	ticks, stop := ticker()
	r := &Relay{conn: conn, queue: make(chan []byte, 600), events: make(chan map[string]any, 66),
		pcm: make(chan []int16, 100), opened: make(chan struct{}), done: make(chan struct{}), closing: make(chan struct{}),
		sendDone: make(chan struct{}), readDone: make(chan struct{}),
		writeLock: make(chan struct{}, 1), ticks: ticks, stopTicks: stop}
	r.writeLock <- struct{}{}
	go r.receive()
	go r.send()
	return r, nil
}

func (r *Relay) Token() string {
	r.tokenMu.Lock()
	defer r.tokenMu.Unlock()
	return r.token
}
func (r *Relay) Events() <-chan map[string]any { return r.events }
func (r *Relay) PCM() <-chan []int16           { return r.pcm }
func (r *Relay) Opened() <-chan struct{}       { return r.opened }
func (r *Relay) Closed() <-chan struct{}       { return r.done }

// Queued is the number of 20 ms frames accepted by SendPCM16 and not yet sent.
func (r *Relay) Queued() int { return len(r.queue) }

func (r *Relay) SendJSON(any) error {
	return fmt.Errorf("casa voice: relay does not support client events")
}

func (r *Relay) SendPCM16(samples []int16) error {
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	select {
	case <-r.done:
		return r.closedReason
	default:
	}
	// sendMu serializes producers; the sender can only free queue capacity.
	if (len(r.pending)+len(samples))/320 > cap(r.queue)-len(r.queue) {
		return fmt.Errorf("casa voice: buffered audio limit exceeded")
	}
	r.pending = append(r.pending, samples...)
	for len(r.pending) >= 320 {
		frame := make([]byte, 640)
		for i, sample := range r.pending[:320] {
			binary.LittleEndian.PutUint16(frame[i*2:], uint16(sample))
		}
		r.pending = r.pending[320:]
		select {
		case <-r.done:
			return r.closedReason
		case r.queue <- frame:
		}
	}
	return nil
}

func (r *Relay) send() {
	defer close(r.sendDone)
	defer r.stopTicks()
	for {
		select {
		case <-r.done:
			return
		case <-r.closing:
			return
		case <-r.ticks:
		}
		for sent := 0; sent < RelayCatchUp; sent++ {
			select {
			case <-r.closing:
				return
			default:
			}
			select {
			case frame := <-r.queue:
				select {
				case <-r.done:
					return
				case <-r.closing:
					return
				case <-r.writeLock:
				}
				select {
				case <-r.closing:
					r.writeLock <- struct{}{}
					return
				default:
				}
				err := r.conn.WriteMessage(websocket.BinaryMessage, frame)
				r.writeLock <- struct{}{}
				if errors.Is(err, websocket.ErrCloseSent) {
					// The reader has answered the peer's close frame and owns its reason.
					return
				}
				if err != nil {
					reason := "write_error"
					select {
					case <-r.closing:
						reason = "stop_failed"
					default:
					}
					r.finish(reason)
					return
				}
			default:
			}
			if r.Queued() <= settledFrames {
				break
			}
		}
	}
}

func (r *Relay) receive() {
	defer close(r.readDone)
	reason := "read_error"
	defer func() { r.finish(reason) }()
	for {
		kind, data, err := r.conn.ReadMessage()
		if err != nil {
			var closeFrame *websocket.CloseError
			// Gorilla also synthesizes a CloseError for an unframed EOF.
			if errors.As(err, &closeFrame) && closeFrame.Code != websocket.CloseAbnormalClosure && closeFrame.Text != "" {
				reason = closeFrame.Text
			}
			return
		}
		switch kind {
		case websocket.BinaryMessage:
			if len(data)%2 != 0 {
				return
			}
			pcm := make([]int16, len(data)/2)
			for i := range pcm {
				pcm[i] = int16(binary.LittleEndian.Uint16(data[2*i:]))
			}
			select {
			case r.pcm <- pcm:
			default:
			}
		case websocket.TextMessage:
			var event map[string]any
			err := json.Unmarshal(data, &event)
			typ, ok := event["type"].(string)
			if err != nil || !ok {
				r.dropped.Add(1)
				continue
			}
			if typ == "ready" {
				session, ok := event["session"].(string)
				if !ok {
					r.dropped.Add(1)
					continue
				}
				r.openOnce.Do(func() {
					r.tokenMu.Lock()
					r.token = session
					r.tokenMu.Unlock()
					close(r.opened)
				})
				continue
			}
			r.eventMu.Lock()
			select {
			case <-r.done:
				r.eventMu.Unlock()
				return
			default:
			}
			// Reserve the last slot for the terminal event, even without a consumer.
			if len(r.events) == cap(r.events)-1 {
				r.eventMu.Unlock()
				reason = "event_overflow"
				return
			}
			r.events <- event
			r.eventMu.Unlock()
		}
	}
}

func (r *Relay) finish(reason string) {
	r.closeOnce.Do(func() {
		r.conn.Close()
		r.eventMu.Lock()
		event := map[string]any{"type": "transport.closed"}
		if reason != "" {
			event["reason"] = reason
		}
		r.events <- event
		r.closedReason = relayClosed(reason)
		close(r.done)
		r.eventMu.Unlock()
	})
}

// Stop ends the session and tells the relay why. The relay accepts four reasons; any other is
// sent as client_error. The reason is not cosmetic: for "user" the relay first flushes the
// buffered tail of the uplink to the provider, for "privacy" it does not, so a physical mute must
// never be reported as "user".
func (r *Relay) Stop(reason string) {
	switch reason {
	case "user", "idle", "privacy", "client_error":
	default:
		reason = "client_error"
	}
	r.stop(reason)
}

// Close stops the session as the user's own end of it.
func (r *Relay) Close() { r.stop("user") }

func (r *Relay) stop(why string) {
	r.userClose.Do(func() {
		select {
		case <-r.done:
			return
		default:
		}
		close(r.closing)
		deadline := time.Now().Add(time.Second)
		// Interrupt an in-flight PCM write; the websocket deadline below also bounds stop.
		if err := r.conn.UnderlyingConn().SetWriteDeadline(deadline); err != nil {
			r.finish("stop_failed")
			return
		}
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		reason := ""
		select {
		case <-r.writeLock:
			if err := r.conn.SetWriteDeadline(deadline); err != nil {
				reason = "stop_failed"
			} else if err := r.conn.WriteJSON(map[string]string{"type": "stop", "reason": why}); err != nil {
				reason = "stop_failed"
			}
			r.writeLock <- struct{}{}
		case <-timer.C:
			reason = "stop_failed"
		case <-r.done:
			return
		}
		r.finish(reason)
	})
}
