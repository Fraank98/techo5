package casavoice

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

type RelayHello struct {
	Gate, Firmware string
}

type Relay struct {
	conn                           *websocket.Conn
	queue                          chan []byte
	events                         chan map[string]any
	pcm                            chan []int16
	opened, done                   chan struct{}
	closeOnce, openOnce, userClose sync.Once
	sendDone, readDone             chan struct{}
	sendMu, tokenMu                sync.Mutex
	eventMu                        sync.Mutex
	progress                       chan struct{}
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
	r := &Relay{conn: conn, queue: make(chan []byte, 600), events: make(chan map[string]any, 65),
		pcm: make(chan []int16, 100), opened: make(chan struct{}), done: make(chan struct{}),
		sendDone: make(chan struct{}), readDone: make(chan struct{}),
		progress:  make(chan struct{}, 1),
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
func (r *Relay) SendJSON(any) error {
	return fmt.Errorf("casa voice: relay does not support client events")
}

func (r *Relay) SendPCM16(samples []int16) error {
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	select {
	case <-r.done:
		return fmt.Errorf("casa voice: session closed")
	default:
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
			return fmt.Errorf("casa voice: session closed")
		case r.queue <- frame:
		default:
			return fmt.Errorf("casa voice: buffered audio limit exceeded")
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
		case <-r.ticks:
			select {
			case r.progress <- struct{}{}:
			default:
			}
			select {
			case frame := <-r.queue:
				select {
				case <-r.done:
					return
				case <-r.writeLock:
				}
				err := r.conn.WriteMessage(websocket.BinaryMessage, frame)
				r.writeLock <- struct{}{}
				if err != nil {
					r.finish()
					return
				}
			default:
			}
		}
	}
}

func (r *Relay) receive() {
	defer close(r.readDone)
	defer r.finish()
	for {
		kind, data, err := r.conn.ReadMessage()
		if err != nil {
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
			for {
				r.eventMu.Lock()
				select {
				case <-r.done:
					r.eventMu.Unlock()
					return
				default:
				}
				if len(r.events) < cap(r.events)-1 {
					r.events <- event
					r.eventMu.Unlock()
					break
				}
				r.eventMu.Unlock()
				select {
				case <-r.progress:
				case <-r.done:
					return
				}
			}
		}
	}
}

func (r *Relay) finish() {
	r.closeOnce.Do(func() {
		r.conn.Close()
		r.eventMu.Lock()
		r.events <- map[string]any{"type": "transport.closed"}
		close(r.done)
		r.eventMu.Unlock()
	})
}

func (r *Relay) Close() {
	r.userClose.Do(func() {
		select {
		case <-r.done:
			return
		default:
		}
		select {
		case <-r.writeLock:
			r.conn.SetWriteDeadline(time.Now().Add(time.Second))
			_ = r.conn.WriteJSON(map[string]string{"type": "stop", "reason": "user"})
			r.writeLock <- struct{}{}
		default:
		}
		r.finish()
	})
}
