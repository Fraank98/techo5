package vad

import (
	"encoding/binary"
	"math"
	"os"
	"testing"
)

// golden is a synthetic voice-like buzz with pauses, nobody's recording, and what silero_vad_v6.onnx
// makes of each of its windows under onnxruntime.
func golden(t testing.TB) (pcm []int16, want []float32) {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.pcm")
	if err != nil {
		t.Fatal(err)
	}
	pcm = make([]int16, len(raw)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(raw[2*i:]))
	}
	raw, err = os.ReadFile("testdata/golden.prob")
	if err != nil {
		t.Fatal(err)
	}
	want = make([]float32, len(raw)/4)
	for i := range want {
		want[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
	}
	if len(pcm) != len(want)*Window {
		t.Fatalf("%d samples for %d windows", len(pcm), len(want))
	}
	return pcm, want
}

func TestStepGivesTheModelsOwnProbabilities(t *testing.T) {
	pcm, want := golden(t)
	d := New()
	speech := 0
	for i, w := range want {
		got := d.Step(pcm[i*Window : (i+1)*Window])
		if math.Abs(float64(got-w)) > 1e-4 {
			t.Fatalf("window %d: %g, want %g", i, got, w)
		}
		if got >= 0.5 {
			speech++
		}
	}
	if speech == 0 {
		t.Fatal("the test sound never reads as speech, so it tests half of nothing")
	}
}

func TestResetStartsANewSound(t *testing.T) {
	pcm, want := golden(t)
	d := New()
	for i := range want {
		d.Step(pcm[i*Window : (i+1)*Window])
	}
	d.Reset()
	for i, w := range want[:40] {
		if got := d.Step(pcm[i*Window : (i+1)*Window]); math.Abs(float64(got-w)) > 1e-4 {
			t.Fatalf("window %d after a reset: %g, want %g as from new", i, got, w)
		}
	}
}

// BenchmarkStep is one 32 ms window, the work a sound over a reply costs 31 times a second.
func BenchmarkStep(b *testing.B) {
	pcm, want := golden(b)
	d := New()
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		at := (i % len(want)) * Window
		d.Step(pcm[at : at+Window])
	}
}
