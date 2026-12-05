package detect

import (
	"testing"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/lib/jarvisv6"
)

type fakeV6Detector struct{ frames int }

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
	worker := startV6Worker(detector)
	worker.queue <- make([]int16, 320)
	select {
	case result := <-worker.results:
		if !result.ready || result.hit != jarvisv6.HitPrimary || result.score != .8 || result.err != nil {
			t.Fatalf("unexpected result %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not answer")
	}
	worker.close()
}
