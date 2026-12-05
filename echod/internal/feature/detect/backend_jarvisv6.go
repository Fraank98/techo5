package detect

import (
	"log/slog"
	"path/filepath"
	"sync"

	"github.com/HuskerMinion/techo5/echod/internal/lib/jarvisv6"
	"github.com/HuskerMinion/techo5/echod/internal/lib/wake"
)

type v6Detector interface {
	Process(frame []int16) (float64, jarvisv6.Hit, bool, error)
}

type v6Result struct {
	score float64
	hit   jarvisv6.Hit
	ready bool
	err   error
}

type v6Worker struct {
	queue   chan []int16
	results chan v6Result
	stop    chan struct{}
	done    chan struct{}
	once    sync.Once
}

func startV6Worker(detector v6Detector) *v6Worker {
	w := &v6Worker{queue: make(chan []int16, 64), results: make(chan v6Result, 64),
		stop: make(chan struct{}), done: make(chan struct{})}
	go w.run(detector)
	return w
}

func (w *v6Worker) run(detector v6Detector) {
	defer close(w.done)
	for {
		select {
		case <-w.stop:
			return
		case frame := <-w.queue:
			score, hit, ready, err := detector.Process(frame)
			result := v6Result{score: score, hit: hit, ready: ready, err: err}
			select {
			case w.results <- result:
			case <-w.stop:
				return
			}
			if err != nil {
				return
			}
		}
	}
}

func (w *v6Worker) close() {
	w.once.Do(func() { close(w.stop) })
	<-w.done
}

// jarvisV6Backend is the Italian multi-model V6 pipeline. Heavy confirmation
// runs off TECHO5's microphone loop, as it does on the Echo Plus.
type jarvisV6Backend struct {
	worker  *v6Worker
	id      string
	score   float64
	gone    []string
	dropped int
}

func (b *jarvisV6Backend) load(m wake.Model) error {
	detector, err := jarvisv6.New(filepath.Dir(m.Path))
	if err != nil {
		return err
	}
	b.close()
	b.worker, b.id = startV6Worker(detector), m.ID
	return nil
}

func (b *jarvisV6Backend) unload(id string) {
	if id == b.id {
		b.close()
	}
}

func (b *jarvisV6Backend) feed(frame []int16) (map[string]float64, bool) {
	if b.worker == nil {
		return nil, false
	}
	updated := false
	for {
		select {
		case result := <-b.worker.results:
			if result.err != nil {
				id := b.id
				slog.Error("V6 wake word dropped: inference failed", "id", id, "err", result.err)
				b.close()
				b.gone = append(b.gone, id)
				return nil, false
			}
			if result.ready {
				b.score = result.score
				if result.hit != jarvisv6.HitNone {
					b.score = 1
					slog.Info("V6 wake accepted", "id", b.id, "path", result.hit)
				}
				updated = true
			}
		default:
			goto drained
		}
	}

drained:
	pcm := append([]int16(nil), frame...)
	select {
	case b.worker.queue <- pcm:
	default:
		clear(pcm)
		b.dropped++
		if b.dropped%100 == 1 {
			slog.Warn("V6 inference queue full", "id", b.id, "dropped", b.dropped)
		}
	}
	if updated {
		return map[string]float64{b.id: b.score}, true
	}
	return nil, false
}

func (b *jarvisV6Backend) failed() []string {
	gone := b.gone
	b.gone = nil
	return gone
}

func (b *jarvisV6Backend) close() {
	if b.worker != nil {
		b.worker.close()
		b.worker = nil
	}
	b.id = ""
	b.score = 0
	b.dropped = 0
}
