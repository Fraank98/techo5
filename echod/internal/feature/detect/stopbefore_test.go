package detect

import (
	"slices"
	"testing"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/lib/wake"
)

type fakeStop struct {
	score float64
	fed   [][]int16
}

func (f *fakeStop) ProcessAudio(pcm []int16) bool {
	f.fed = append(f.fed, slices.Clone(pcm))
	return false
}

func (f *fakeStop) SlidingAverage() float64 { return f.score }

func level(v int16) []int16 {
	frame := make([]int16, 320)
	for i := range frame {
		frame[i] = v
	}
	return frame
}

func TestAStopHeardBeforeTheCancellerCountsOnlyWithASoundAfterIt(t *testing.T) {
	now := time.Unix(1000, 0)
	scorer := &fakeStop{score: .9}
	b := earBefore{det: scorer}

	b.hear(level(100), now)
	b.after(level(20), now)
	if got := b.with(.1, now); got != .1 {
		t.Errorf("counted %v with only the speaker's remains after the canceller", got)
	}
	b.after(level(2000), now)
	if got := b.with(.1, now.Add(20*time.Millisecond)); got != .9 {
		t.Errorf("a stop over the reply with a voice after the canceller scored %v, want 0.9", got)
	}
	if got := b.with(.1, now.Add(beforeFresh+time.Millisecond)); got != .1 {
		t.Errorf("a score from before the canceller still counted when stale: %v", got)
	}
	later := now.Add(nearFresh + time.Millisecond)
	b.hear(level(100), later)
	if got := b.with(.1, later); got != .1 {
		t.Errorf("counted %v long after the last sound after the canceller", got)
	}
	scorer.score = .2
	b.after(level(2000), later)
	b.hear(level(100), later)
	if got := b.with(.6, later); got != .6 {
		t.Errorf("the lower score from before the canceller replaced the one after it: %v", got)
	}

	b.hear([]int16{100, 3000, -3000}, later)
	if got := scorer.fed[len(scorer.fed)-1]; !slices.Equal(got, []int16{1600, 32767, -32768}) {
		t.Errorf("fed %v, want the frame 24 dB up and held inside 16 bits", got)
	}
}

func TestTheEngineHearsBeforeTheCancellerOnlyWhileToldTo(t *testing.T) {
	model := wake.Model{ID: "stop", Kind: wake.KindMicroWakeWord, Path: "stop.tflite"}
	scorer := &fakeStop{score: .8}
	e := New(StopSlot+1, nil)
	e.slots[StopSlot] = slot{model: model, loaded: true}
	e.before = earBefore{det: scorer, key: beforeKey(model)}

	e.hearBefore(level(100))
	open := false
	e.StopBefore = func() bool { return open }
	e.hearBefore(level(100))
	if len(scorer.fed) != 0 {
		t.Fatalf("heard %d frames before the canceller while told not to", len(scorer.fed))
	}
	open = true
	e.hearBefore(level(100))
	e.quiet = true
	e.hearBefore(level(100))
	if len(scorer.fed) != 1 {
		t.Errorf("heard %d frames, want the one it was told to hear with the microphones on", len(scorer.fed))
	}
}
