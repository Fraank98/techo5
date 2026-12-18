package detect

import (
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/Fraank98/jarvis-speaker/core/jarvisv6"
	"github.com/HuskerMinion/techo5/echod/internal/lib/wake"
)

type v6Detector interface {
	Process(frame []int16) (float64, jarvisv6.Hit, bool, error)
	Diagnose() (jarvisv6.Diagnosis, []int16, error)
	Rejected() (jarvisv6.Attempt, bool)
	Reset()
}

type v6Frame struct {
	pcm   []int16
	at    time.Time
	epoch uint64
}

type v6Result struct {
	diagnosis *jarvisv6.Diagnosis
	rejected  *jarvisv6.Attempt
	clip      *wakeClip
	at        time.Time
	decided   time.Time
	queued    time.Duration
	epoch     uint64
	score     float64
	hit       jarvisv6.Hit
	ready     bool
	err       error
}

type v6Worker struct {
	queue   chan v6Frame
	results chan v6Result
	stop    chan struct{}
	done    chan struct{}
	once    sync.Once
}

func startV6Worker(detector v6Detector, notify chan<- struct{}) *v6Worker {
	const frames = jarvisv6.MaxWakeAge / (20 * time.Millisecond)
	w := &v6Worker{queue: make(chan v6Frame, frames), results: make(chan v6Result, frames),
		stop: make(chan struct{}), done: make(chan struct{})}
	go w.run(detector, notify)
	return w
}

func (w *v6Worker) run(detector v6Detector, notify chan<- struct{}) {
	defer close(w.done)
	var epoch uint64
	var skipped bool
	for {
		select {
		case <-w.stop:
			return
		case frame := <-w.queue:
			queued := time.Since(frame.at)
			if queued > jarvisv6.MaxWakeAge {
				clear(frame.pcm)
				skipped = true
				continue
			}
			if skipped || frame.epoch != epoch {
				detector.Reset()
				epoch, skipped = frame.epoch, false
			}
			score, hit, ready, err := detector.Process(frame.pcm)
			clear(frame.pcm)
			result := v6Result{at: frame.at, epoch: epoch, score: score, hit: hit, ready: ready, err: err}
			confirmed := err == nil && ready && hit.CanWake(time.Since(frame.at))
			if confirmed {
				result.decided, result.queued = time.Now(), queued
				detail, pcm, diagnosticErr := detector.Diagnose()
				if diagnosticErr != nil {
					slog.Warn("V6 evidence unavailable", "err", diagnosticErr)
				} else {
					result.diagnosis = &detail
					result.clip = armedClip(wakePipe, frame.at, pcm)
				}
				if result.clip == nil {
					clear(pcm)
				}
			} else if near, ok := detector.Rejected(); err == nil && ok {
				result.rejected = &near
			}
			select {
			case w.results <- result:
				if confirmed {
					// One notification drains all results. Never wait for the mic loop.
					select {
					case notify <- struct{}{}:
					default:
					}
				}
			case <-w.stop:
				result.clip.erase()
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
	for len(w.results) > 0 {
		result := <-w.results
		result.clip.erase()
	}
}

// jarvisV6Backend is the Italian multi-model V6 pipeline. Heavy confirmation
// runs off TECHO5's microphone loop, as it does on the Echo Plus.
type jarvisV6Backend struct {
	worker     *v6Worker
	notify     chan<- struct{}
	id         string
	epoch      uint64
	gone       []string
	dropped    int
	rejectedAt time.Time
}

// rejectedEvery keeps sustained music or a television from filling the log with near words.
const rejectedEvery = time.Second

// unsureWake is what a wake scores when V6 accepted it and the conversation model is not sure of
// it. It sits under the wake word's threshold for a quiet room (0.85) and over the one it takes
// with nothing set while the speaker plays (0.75), so talk near the device no longer wakes it and
// a call over music, which the canceller leaves scoring low, still does.
const unsureWake = .80

// sureDialogue is the dialogue score from which a wake is sure. The owner's 29 recorded calls
// score 19.6 and up, at their own level and 10 and 20 dB under it, and every command this device
// was really given in a quiet room 21.5 and up. Talk near it that woke it scored 16.1, 16.9 and
// 18.8 among those an earlier bar of 15 let through, and the recorded dialogues 13 and under but
// for one. The embedding score told no wake from a call that the dialogue score did not.
const sureDialogue = 19

func wakeScore(d *jarvisv6.Diagnosis) float64 {
	if d == nil || d.Dialogue >= sureDialogue {
		return 1
	}
	return unsureWake
}

func (b *jarvisV6Backend) reject(near jarvisv6.Attempt, now time.Time) bool {
	if now.Sub(b.rejectedAt) < rejectedEvery {
		return false
	}
	b.rejectedAt = now
	slog.Info("V6 wake rejected", "id", b.id, "why", near.Why(), "primary", near.Primary,
		"phonetic", near.Phonetic, "verified", near.Verified, "timed", near.Timed, "temporal", near.Temporal,
		"scored", near.Scored, "embedding", near.Embedding, "dialogue", near.Dialogue,
		"rms_dbfs", near.RMSDBFS, "crest_db", near.CrestDB, "active_ms", near.ActiveMS,
		"zcr", near.ZeroCrossingRate)
	return true
}

func (b *jarvisV6Backend) load(m wake.Model) error {
	detector, err := jarvisv6.New(filepath.Dir(m.Path))
	if err != nil {
		return err
	}
	b.close()
	b.worker, b.id = startV6Worker(detector, b.notify), m.ID
	return nil
}

func (b *jarvisV6Backend) unload(id string) {
	if id == b.id {
		b.close()
	}
}

// Only the audio caller submits frames. Drain pending work on discontinuity;
// an inference already in flight cannot cross the epoch boundary.
func (b *jarvisV6Backend) gap() {
	b.epoch++
	for {
		select {
		case frame := <-b.worker.queue:
			clear(frame.pcm)
			b.dropped++
		default:
			return
		}
	}
}

// Unlike a microphone gap, overflow leaves a contiguous suffix available.
// Retain 64 frames to prime V6 and 16 of speech context. Never replay
// across a hole if the worker took any frames while we were draining.
func (b *jarvisV6Backend) recoverOverflow() {
	q := b.worker.queue
	b.epoch++
	const warmup = 80
	keep := min(warmup, cap(q)-1)
	var recent [warmup]v6Frame
	n := 0
	for i := range cap(q) {
		select {
		case frame := <-q:
			if i < cap(q)-keep {
				clear(frame.pcm)
				b.dropped++
				continue
			}
			frame.epoch = b.epoch
			recent[n] = frame
			n++
		default:
			for _, frame := range recent[:n] {
				clear(frame.pcm)
			}
			b.dropped += n
			return
		}
	}
	for _, frame := range recent[:n] {
		q <- frame
	}
}

func (b *jarvisV6Backend) feed(frame []int16) (map[string]float64, bool) {
	at := time.Now()
	scores, fresh := b.drain()
	if b.worker != nil {
		if len(b.worker.queue) == cap(b.worker.queue) {
			b.recoverOverflow()
			slog.Warn("V6 inference queue full", "id", b.id, "dropped", b.dropped)
		}
		b.worker.queue <- v6Frame{pcm: append([]int16(nil), frame...), at: at, epoch: b.epoch}
	}
	return scores, fresh
}

func (b *jarvisV6Backend) drain() (map[string]float64, bool) {
	if b.worker == nil {
		return nil, false
	}
	updated := false
	var confirmed v6Result
	for {
		select {
		case result := <-b.worker.results:
			if result.err != nil {
				confirmed.clip.erase()
				id := b.id
				slog.Error("V6 wake word dropped: inference failed", "id", id, "err", result.err)
				b.close()
				b.gone = append(b.gone, id)
				return nil, false
			}
			if result.ready && result.epoch == b.epoch {
				if result.rejected != nil {
					b.reject(*result.rejected, time.Now())
				}
				if result.hit.CanWake(time.Since(result.at)) {
					confirmed.clip.erase()
					confirmed = result
					result.clip = nil
				}
				updated = true
			}
			result.clip.erase()
		default:
			goto drained
		}
	}

drained:
	if updated {
		score := 0.0
		if confirmed.hit != jarvisv6.HitNone {
			score = wakeScore(confirmed.diagnosis)
			now := time.Now()
			slog.Info("V6 wake accepted", "id", b.id, "path", confirmed.hit, "score", score,
				"lag_ms", now.Sub(confirmed.at).Milliseconds(), "queue_ms", confirmed.queued.Milliseconds(),
				"inference_ms", (confirmed.decided.Sub(confirmed.at) - confirmed.queued).Milliseconds(),
				"dispatch_us", now.Sub(confirmed.decided).Microseconds())
			if d := confirmed.diagnosis; d != nil {
				slog.Info("V6 evidence", "primary", d.Primary, "phonetic", d.Phonetic,
					"temporal", d.Temporal, "temporal_age_ms", d.TemporalAgeMS,
					"embedding", d.Embedding, "dialogue", d.Dialogue, "rms_dbfs", d.RMSDBFS,
					"crest_db", d.CrestDB, "active_ms", d.ActiveMS, "zcr", d.ZeroCrossingRate)
			}
			confirmed.clip.send()
		}
		return map[string]float64{b.id: score}, true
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
	b.epoch = 0
	b.dropped = 0
}
