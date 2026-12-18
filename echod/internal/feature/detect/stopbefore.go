package detect

import (
	"log/slog"
	"math"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/lib/wake"
)

// earBefore hears the stop word in what the factory voice chain is handed while the speaker plays,
// ahead of the chain (mic.ListenBefore). The chain takes the speaker out and wears a short word said
// over it down with it: over one reply five "stop"s scored 0.75 once after the chain and 0.76, 0.90
// and 0.97 before it, where a transcriber heard "Stoke" after and "Stop!" before. The speaker is
// still in what comes before, so a score from here counts only while the chain's own output, which
// has no speaker in it, carries a sound from the room: the assistant saying the word does not stop
// itself.
type earBefore struct {
	det    stopScorer
	key    string // the model det was made from (beforeKey)
	failed string // the model that would not load, so it is tried once
	lifted []int16

	score  float64
	at     time.Time // when score was made
	nearAt time.Time // when the chain's output last carried a sound
	told   time.Time
}

type stopScorer interface {
	ProcessAudio([]int16) bool
	SlidingAverage() float64
}

const (
	// beforeLift brings what the chain is handed, some 30 dB under what it gives back, into the
	// range the model was measured in: 24 dB.
	beforeLift = 16
	// beforeFresh is how old a score from before the chain may be and still count: the two streams
	// arrive a frame at a time on channels of their own.
	beforeFresh = 100 * time.Millisecond
	// nearLeast is a frame of the chain's output with a sound of the room in it: -45 dBFS, where the
	// speaker alone leaves -63 and under and a voice -15 to -35. nearFresh is how long ago one may be.
	nearLeast = 184
	nearFresh = 700 * time.Millisecond
)

func beforeKey(m wake.Model) string { return m.ID + "\x00" + m.Path }

// hear scores one frame from before the chain.
func (b *earBefore) hear(frame []int16, now time.Time) {
	b.lifted = b.lifted[:0]
	for _, v := range frame {
		b.lifted = append(b.lifted, int16(max(math.MinInt16, min(math.MaxInt16, int(v)*beforeLift))))
	}
	b.det.ProcessAudio(b.lifted)
	b.score, b.at = b.det.SlidingAverage(), now
}

// after notes a frame of the chain's output.
func (b *earBefore) after(frame []int16, now time.Time) {
	if b.det == nil || len(frame) == 0 {
		return
	}
	var sum float64
	for _, v := range frame {
		sum += float64(v) * float64(v)
	}
	if sum/float64(len(frame)) >= nearLeast*nearLeast {
		b.nearAt = now
	}
}

// with is the stop word's score after the chain with the one from before it counted in.
func (b *earBefore) with(after float64, now time.Time) float64 {
	if b.det == nil || now.Sub(b.at) > beforeFresh || now.Sub(b.nearAt) > nearFresh || b.score <= after {
		return after
	}
	if b.score >= NearMiss && now.Sub(b.told) >= time.Second {
		b.told = now
		slog.Info("stop word heard before the canceller", "score", b.score, "after", after)
	}
	return b.score
}

// hearBefore feeds the stop word what the canceller was handed, while StopBefore says to.
func (e *Engine) hearBefore(frame []int16) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.quiet || e.StopBefore == nil || len(e.slots) <= StopSlot || !e.StopBefore() {
		return
	}
	s := e.slots[StopSlot]
	key := beforeKey(s.model)
	if !s.loaded || s.model.Kind != wake.KindMicroWakeWord || key == e.before.failed {
		return
	}
	if e.before.det == nil || e.before.key != key {
		det, err := NewDetector(s.model)
		if err != nil {
			slog.Warn("stop word not heard before the canceller", "id", s.model.ID, "err", err)
			e.before = earBefore{failed: key}
			return
		}
		e.before = earBefore{det: det, key: key}
		slog.Info("stop word also heard before the canceller", "id", s.model.ID)
	}
	began := time.Now()
	e.before.hear(frame, began)
	e.spent[wake.KindMicroWakeWord] += time.Since(began)
}
