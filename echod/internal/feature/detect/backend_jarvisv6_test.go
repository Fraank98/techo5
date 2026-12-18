package detect

import (
	"context"
	"testing"
	"time"

	"github.com/Fraank98/jarvis-speaker/core/jarvisv6"
	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/mic"
	"github.com/HuskerMinion/techo5/echod/internal/lib/wake"
)

type fakeV6Detector struct{ frames int }

func (d *fakeV6Detector) Reset() { d.frames = 0 }

// The second frame of a stream is a word that came close and did not wake.
func (d *fakeV6Detector) Rejected() (jarvisv6.Attempt, bool) {
	return jarvisv6.Attempt{Verified: true}, d.frames == 2
}

func (d *fakeV6Detector) Diagnose() (jarvisv6.Diagnosis, []int16, error) {
	return jarvisv6.Diagnosis{Dialogue: 20}, nil, nil
}

func (d *fakeV6Detector) Process(frame []int16) (float64, jarvisv6.Hit, bool, error) {
	d.frames++
	hit := jarvisv6.HitNone
	if d.frames == 1 {
		hit = jarvisv6.HitPrimary
	}
	return .8, hit, true, nil
}

func TestV6WorkerRunsOffTheAudioCaller(t *testing.T) {
	detector := &fakeV6Detector{}
	worker := startV6Worker(detector, nil)
	worker.queue <- v6Frame{pcm: make([]int16, 320), at: time.Now()}
	select {
	case result := <-worker.results:
		if !result.ready || result.hit != jarvisv6.HitPrimary || result.score != .8 || result.err != nil {
			t.Fatalf("unexpected result %+v", result)
		}
		if result.diagnosis == nil || result.diagnosis.Dialogue != 20 {
			t.Fatal("confirmation lost its evidence")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not answer")
	}
	worker.queue <- v6Frame{pcm: make([]int16, 320), at: time.Now(), epoch: 1}
	select {
	case result := <-worker.results:
		if result.hit != jarvisv6.HitPrimary || result.epoch != 1 {
			t.Fatalf("frame after a gap continued the old stream: %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not reset")
	}
	worker.close()
}

func TestV6RejectedWordReachesTheLogWithoutWaking(t *testing.T) {
	worker := startV6Worker(&fakeV6Detector{}, nil)
	defer worker.close()
	for range 2 {
		worker.queue <- v6Frame{pcm: make([]int16, 320), at: time.Now()}
	}
	for frame := 1; frame <= 2; frame++ {
		select {
		case result := <-worker.results:
			if (result.rejected != nil) != (frame == 2) || (frame == 2 && result.hit != jarvisv6.HitNone) {
				t.Fatalf("frame %d: %+v", frame, result)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("worker did not answer")
		}
	}
	b := jarvisV6Backend{id: "jarvis_v6"}
	at := time.Now()
	if !b.reject(jarvisv6.Attempt{}, at) || b.reject(jarvisv6.Attempt{}, at.Add(rejectedEvery/2)) ||
		!b.reject(jarvisv6.Attempt{}, at.Add(rejectedEvery)) {
		t.Fatal("rejected words are not paced at one per interval")
	}
}

func TestV6WakeTheConversationModelsDoubtScoresUnderTheQuietThreshold(t *testing.T) {
	for _, c := range []struct {
		evidence jarvisv6.Diagnosis
		want     float64
	}{
		// Three wakes on talk near the device on 2026-12-18, the last let through by a bar of 15.
		{jarvisv6.Diagnosis{Embedding: .519, Dialogue: 7.24}, unsureWake},
		{jarvisv6.Diagnosis{Embedding: -1.71, Dialogue: 12.17}, unsureWake},
		{jarvisv6.Diagnosis{Embedding: .997, Dialogue: 16.13}, unsureWake},
		// A command given that day, and the weakest of the owner's recorded calls.
		{jarvisv6.Diagnosis{Embedding: 1.69, Dialogue: 21.5}, 1},
		{jarvisv6.Diagnosis{Embedding: -1.79, Dialogue: 19.59}, 1},
	} {
		worker := &v6Worker{queue: make(chan v6Frame, 1), results: make(chan v6Result, 1)}
		b := jarvisV6Backend{worker: worker, id: "jarvis_v6"}
		worker.results <- v6Result{score: 1, hit: jarvisv6.HitPrimary, ready: true, at: time.Now(), diagnosis: &c.evidence}
		if got, fresh := b.feed(nil); !fresh || got[b.id] != c.want {
			t.Errorf("%+v scored %v, want %v", c.evidence, got, c.want)
		}
	}
	if !(unsureWake < config.DefaultThreshold && unsureWake >= config.DefaultThreshold-config.DefaultPlayingSlack) {
		t.Fatal("an unsure wake must fall between the quiet threshold and the default one for playing")
	}
}

func TestV6OnlyConfirmedResultsReachTheWakeThreshold(t *testing.T) {
	worker := &v6Worker{queue: make(chan v6Frame, 3), results: make(chan v6Result, 2)}
	b := jarvisV6Backend{worker: worker, id: "jarvis_v6"}
	// Both values opened turns in the field without a matching V6 confirmation.
	for _, score := range []float64{.8725889921188354, .8636310696601868} {
		worker.results <- v6Result{score: score, ready: true, at: time.Now()}
		if got, fresh := b.feed(nil); fresh && got[b.id] != 0 {
			t.Errorf("unconfirmed primary score reached the wake engine: %v", got)
		}
	}
	worker.results <- v6Result{score: 1, hit: jarvisv6.HitRecheck, ready: true, at: time.Now()}
	worker.results <- v6Result{score: .1, ready: true, at: time.Now()}
	if got, fresh := b.feed(nil); !fresh || got[b.id] != 1 {
		t.Errorf("subsequent frame erased confirmation: %v", got)
	}
}

func TestV6ConfirmationWakesWithoutAnotherMicFrame(t *testing.T) {
	e := New(1, mic.New())
	raw, err := e.engineFor(wake.KindJarvisV6)
	if err != nil {
		t.Fatal(err)
	}
	b := raw.(*jarvisV6Backend)
	b.id = "jarvis_v6"
	b.worker = startV6Worker(&fakeV6Detector{}, b.notify)
	e.slots[0] = slot{loaded: true, model: model(b.id, wake.KindJarvisV6)}
	fired := make(chan int, 1)
	e.OnDetect = func(slot int) { fired <- slot }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if err := e.Close(); err != nil {
			t.Error(err)
		}
	}()
	e.score(make([]int16, 320), e.source)
	select {
	case slot := <-fired:
		if slot != 0 {
			t.Fatalf("woke slot %d", slot)
		}
	case <-time.After(time.Second):
		t.Fatal("confirmed wake was stranded until another frame")
	}
}

func TestV6BacklogCannotWakeWithOldAudio(t *testing.T) {
	w := &v6Worker{queue: make(chan v6Frame, 1), results: make(chan v6Result, 1)}
	b := jarvisV6Backend{worker: w, id: "jarvis_v6"}
	w.results <- v6Result{hit: jarvisv6.HitPrimary, ready: true, at: time.Now().Add(-3 * time.Second)}
	if got, _ := b.feed([]int16{1}); got[b.id] != 0 {
		t.Fatal("late confirmation woke the device")
	}
	b.feed([]int16{2}) // congested worker: retain the newest audio
	frame := <-w.queue
	if frame.pcm[0] != 2 || frame.epoch == 0 {
		t.Fatalf("overflow retained old audio: %+v", frame)
	}
	w.results <- v6Result{hit: jarvisv6.HitPrimary, ready: true, at: time.Now()}
	if got, _ := b.feed([]int16{3}); got[b.id] != 0 {
		t.Fatal("pre-gap inference woke the new stream")
	}
}

func TestV6OverflowKeepsContiguousWarmupButMicGapDoesNot(t *testing.T) {
	// No consumer: reproduce a worker blocked for the entire 2.1 s budget.
	w := &v6Worker{queue: make(chan v6Frame, 105), results: make(chan v6Result, 1)}
	b := jarvisV6Backend{worker: w, id: "jarvis_v6"}
	start := time.Now().Add(-jarvisv6.MaxWakeAge)
	for i := range cap(w.queue) {
		w.queue <- v6Frame{pcm: []int16{int16(i)}, at: start.Add(time.Duration(i) * 20 * time.Millisecond)}
	}
	b.feed([]int16{105})
	if len(w.queue) != 81 || b.dropped != 25 {
		t.Fatalf("queued %d frames, dropped %d", len(w.queue), b.dropped)
	}
	for i := 25; i < 105; i++ {
		frame := <-w.queue
		if frame.pcm[0] != int16(i) || frame.epoch != 1 || frame.at != start.Add(time.Duration(i)*20*time.Millisecond) {
			t.Fatalf("warmup lost continuity or age at %d: %+v", i, frame)
		}
	}
	w.results <- v6Result{at: time.Now(), hit: jarvisv6.HitPrimary, ready: true}
	if _, fresh := b.drain(); fresh {
		t.Fatal("in-flight confirmation crossed the overflow")
	}
	b.gap()
	if b.epoch != 2 || len(w.queue) != 0 {
		t.Fatal("preserved audio across a microphone gap")
	}
}
