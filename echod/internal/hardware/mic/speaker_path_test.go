package mic

import (
	"math"
	"math/rand"
	"testing"
)

func TestSpeakerPathPreservesIndependentVoiceOverLearnedEcho(t *testing.T) {
	p := newSpeakerPath()
	rng := rand.New(rand.NewSource(42))
	var mic, ref, near [FrameSamples]int16
	var history [811]int16
	var errorEnergy, nearEnergy float64
	at := 0
	for frame := range 300 {
		for i := range ref {
			ref[i] = int16(rng.Intn(10000) - 5000)
			echo := float64(history[(at+len(history)-9)%len(history)])*.18 +
				float64(history[(at+len(history)-516)%len(history)])*.025
			history[at] = ref[i]
			at = (at + 1) % len(history)
			if frame >= 200 {
				near[i] = int16(rng.Intn(701) - 350)
			}
			mic[i] = near[i] + int16(echo)
		}
		out := p.clean(mic[:], ref[:])
		if frame >= 200 {
			for i, v := range out {
				e := float64(v) - float64(near[i])
				errorEnergy += e * e
				nearEnergy += float64(near[i]) * float64(near[i])
			}
		}
	}
	if rmsRatio := math.Sqrt(errorEnergy / nearEnergy); rmsRatio > .3 {
		t.Fatalf("remaining echo and speech error %.3f of near-end RMS", rmsRatio)
	}
	clear(mic[:])
	clear(ref[:])
	for _, v := range p.clean(mic[:], ref[:]) {
		if v != 0 {
			t.Fatal("echo tail returned after both input channels were muted")
		}
	}
}

func BenchmarkSpeakerPathPlayback(b *testing.B) {
	p := newSpeakerPath()
	var mic, ref [FrameSamples]int16
	for i := range ref {
		ref[i], mic[i] = int16((i*307)%7000), int16((i*97)%3000)
	}
	b.ReportAllocs()
	for b.Loop() {
		p.clean(mic[:], ref[:])
	}
}
