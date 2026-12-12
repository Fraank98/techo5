package mic

import (
	"math"

	"github.com/HuskerMinion/techo5/echod/internal/lib/fft"
)

const (
	pathFFT    = 2048
	pathTaps   = pathFFT / 2
	pathFrames = 16
)

// speakerPath subtracts a causal estimate of loudspeaker leakage before factory
// suppression. A proposed path never processes user audio until it has beaten
// the current one on a subsequent, disjoint block of capture samples.
type speakerPath struct {
	plan          *fft.FFT
	window        [pathFFT]float32
	ref, mic      [pathFFT]float32
	power         [pathFFT]float32
	cross         [pathFFT]complex64
	active, trial [pathFFT]complex64
	x, y, scratch [pathFFT]complex64
	activeError   float64
	trialError    float64
	refEnergy     float64
	level         float64
	frames, tail  int
	out           [FrameSamples]int16
}

func newSpeakerPath() *speakerPath {
	p := &speakerPath{plan: fft.New(pathFFT), level: 1}
	for i := range p.window {
		p.window[i] = float32(.5 - .5*math.Cos(2*math.Pi*float64(i)/(pathFFT-1)))
	}
	return p
}

func (p *speakerPath) clean(mic, ref []int16) []int16 {
	if len(mic) != FrameSamples || len(ref) != FrameSamples {
		return mic
	}
	const offset = pathFFT - FrameSamples
	copy(p.ref[:], p.ref[FrameSamples:])
	copy(p.mic[:], p.mic[FrameSamples:])
	var energy float64
	empty := true
	for i, v := range ref {
		p.ref[offset+i], p.mic[offset+i] = float32(v), float32(mic[i])
		energy += float64(v) * float64(v)
		empty = empty && v == 0 && mic[i] == 0
	}
	if energy > 0 {
		p.tail = pathFFT
	} else if p.tail <= 0 {
		return mic
	} else {
		p.tail -= FrameSamples
	}
	for i, v := range p.ref {
		p.x[i] = complex(v, 0)
	}
	p.plan.Forward(p.x[:])
	for i, v := range p.x {
		p.scratch[i] = v * p.active[i]
		p.y[i] = v * p.trial[i]
	}
	p.plan.Inverse(p.scratch[:])
	p.plan.Inverse(p.y[:])
	var predictedEnergy, micEnergy, correlation float64
	for i, v := range mic {
		predicted := float64(real(p.scratch[offset+i]))
		predictedEnergy += predicted * predicted
		micEnergy += float64(v) * float64(v)
		correlation += float64(v) * predicted
		e := float64(v) - predicted
		t := float64(v) - float64(real(p.y[offset+i]))
		p.activeError += e * e
		p.trialError += t * t
	}
	// A volume step changes the scale, not the shape, of the predicted echo.
	// Keep the last scale through double talk; never estimate it from unrelated speech.
	if predictedEnergy > FrameSamples*4 && correlation > 0 && correlation*correlation > .90*predictedEnergy*micEnergy {
		p.level = max(.5, min(2, correlation/predictedEnergy))
	}
	for i, v := range mic {
		e := float64(v) - p.level*float64(real(p.scratch[offset+i]))
		p.out[i] = int16(max(-32768, min(32767, math.Round(e))))
	}
	p.refEnergy += energy
	p.observe()
	if empty {
		return mic
	}
	return p.out[:]
}

func (p *speakerPath) observe() {
	for i, w := range p.window {
		p.x[i] = complex(p.ref[i]*w, 0)
		p.y[i] = complex(p.mic[i]*w, 0)
	}
	p.plan.Forward(p.x[:])
	p.plan.Forward(p.y[:])
	for i, v := range p.x {
		p.power[i] = .985*p.power[i] + real(v*fft.Conj(v))
		p.cross[i] = .985*p.cross[i] + p.y[i]*fft.Conj(v)
	}
	p.frames++
	if p.frames != pathFrames {
		return
	}
	if p.refEnergy > pathFrames*FrameSamples*36 {
		if p.trialError < .98*p.activeError {
			p.active = p.trial
		}
		var peak float32
		for _, v := range p.power {
			peak = max(peak, v)
		}
		floor := max(1, peak*1e-5)
		for i, power := range p.power {
			p.scratch[i] = (p.cross[i] - complex(power, 0)*p.active[i]) / complex(power+floor, 0)
		}
		p.plan.Inverse(p.scratch[:])
		clear(p.scratch[pathTaps:])
		p.plan.Forward(p.scratch[:])
		for i, v := range p.active {
			p.trial[i] = v + p.scratch[i]
		}
	}
	p.frames, p.activeError, p.trialError, p.refEnergy = 0, 0, 0, 0
}
