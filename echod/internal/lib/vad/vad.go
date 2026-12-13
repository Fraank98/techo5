// Package vad says how likely a stretch of sound is to be somebody speaking, which loudness does not: a
// cough, a knock and a phone put down on the table are as loud as a voice.
//
// It is Silero VAD v6, the 16 kHz model (https://github.com/snakers4/silero-vad, MIT), run by the code
// here rather than by a runtime: a short-time spectrum, four small convolutions, one recurrent layer and
// a sigmoid, 309121 numbers in all. assets/silero_vad_16k.bin is the tensors of silero_vad_v6.onnx
// (sha256 4cbf549b...f1be17d2) one after another as little-endian float32, in the order load reads them:
// the convolutions as [out][tap][in] and the recurrent layer's two biases added together.
package vad

import (
	_ "embed"
	"encoding/binary"
	"math"
	"sync"

	"github.com/HuskerMinion/techo5/echod/internal/lib/vec"
)

// Window is how many samples Step takes: 32 ms at 16 kHz, the one size the model was made for.
const Window = 512

const (
	lookback = 64 // samples before the window that the model is shown again
	fftSize  = 256
	hop      = 128
	bins     = fftSize/2 + 1
	hidden   = 128
	// spectra is how many spectra the window, its lookback and their reflection past the end make.
	spectra = (lookback+Window+lookback-fftSize)/hop + 1
)

//go:embed assets/silero_vad_16k.bin
var weights []byte

// conv is a convolution three frames wide over frames of in numbers, padded by a frame at each end.
type conv struct {
	in, out, stride int
	w               []float32 // [out][3][in]
	b               []float32
}

type model struct {
	basis  []float32 // [2*bins][fftSize]: the real parts of the spectrum, then the imaginary ones
	convs  [4]conv
	wx, wh []float32 // [4*hidden][hidden]: input, output, forget and cell gates, in that order
	bias   []float32
	outW   []float32
	outB   float32
}

var load = sync.OnceValue(func() *model {
	at := 0
	take := func(n int) []float32 {
		f := make([]float32, n)
		for i := range f {
			f[i] = math.Float32frombits(binary.LittleEndian.Uint32(weights[at+4*i:]))
		}
		at += 4 * n
		return f
	}
	m := &model{basis: take(2 * bins * fftSize)}
	in := bins
	for i, shape := range [4]struct{ out, stride int }{{128, 1}, {64, 2}, {64, 2}, {hidden, 1}} {
		m.convs[i] = conv{in: in, out: shape.out, stride: shape.stride, w: take(shape.out * 3 * in), b: take(shape.out)}
		in = shape.out
	}
	m.wx, m.wh, m.bias = take(4*hidden*hidden), take(4*hidden*hidden), take(4*hidden)
	m.outW, m.outB = take(hidden), take(1)[0]
	if at != len(weights) {
		panic("vad: the weights are not the model's")
	}
	return m
})

// Detector hears one stream of sound, a window at a time. It is not safe for concurrent use.
type Detector struct {
	m     *model
	x     [lookback + Window + lookback]float32
	h, c  [hidden]float32
	a, b  [spectra * bins]float32
	gates [4 * hidden]float32
}

func New() *Detector { return &Detector{m: load()} }

// Reset forgets what has been heard, so the next window is the first of a new sound.
//
// The model carries what it heard forward, and after a long stretch without a voice it is slow to
// believe one: the same sentence scored 0.35 to 0.58 at the end of 52 s of other sound and 0.75 to 0.94
// heard from half a second before it (Echo Dot 5th gen microphones, 2026-12-10). So a sound is heard
// from a Reset.
func (d *Detector) Reset() {
	d.x, d.h, d.c = [len(d.x)]float32{}, [hidden]float32{}, [hidden]float32{}
}

// Step is how likely the Window samples of pcm, 16 kHz mono, are to be speech, from 0 to 1, given the
// windows before them.
func (d *Detector) Step(pcm []int16) float32 {
	m := d.m
	copy(d.x[:lookback], d.x[Window:Window+lookback])
	for i, s := range pcm[:Window] {
		d.x[lookback+i] = float32(s) / 32768
	}
	end := lookback + Window
	for i := range lookback {
		d.x[end+i] = d.x[end-2-i]
	}

	frames := spectra
	in, out := d.a[:], d.b[:]
	for f := range frames {
		samples := d.x[f*hop : f*hop+fftSize]
		for k := range bins {
			re := vec.Dot(m.basis[k*fftSize:(k+1)*fftSize], samples)
			im := vec.Dot(m.basis[(bins+k)*fftSize:(bins+k+1)*fftSize], samples)
			in[f*bins+k] = float32(math.Sqrt(float64(re*re + im*im)))
		}
	}

	for _, c := range m.convs {
		n := (frames-1)/c.stride + 1
		for j := range n {
			for o := range c.out {
				sum := c.b[o]
				for tap := range 3 {
					if from := j*c.stride + tap - 1; from >= 0 && from < frames {
						w := m.tap(c, o, tap)
						sum += vec.Dot(w, in[from*c.in:(from+1)*c.in])
					}
				}
				out[j*c.out+o] = max(sum, 0)
			}
		}
		frames, in, out = n, out, in
	}

	y := in[:hidden]
	for g := range d.gates {
		d.gates[g] = m.bias[g] + vec.Dot(m.wx[g*hidden:(g+1)*hidden], y) + vec.Dot(m.wh[g*hidden:(g+1)*hidden], d.h[:])
	}
	sum := m.outB
	for k := range hidden {
		input, output, forget := sigmoid(d.gates[k]), sigmoid(d.gates[hidden+k]), sigmoid(d.gates[2*hidden+k])
		d.c[k] = forget*d.c[k] + input*tanh(d.gates[3*hidden+k])
		d.h[k] = output * tanh(d.c[k])
		sum += m.outW[k] * max(d.h[k], 0)
	}
	return sigmoid(sum)
}

func (m *model) tap(c conv, out, tap int) []float32 {
	at := (out*3 + tap) * c.in
	return c.w[at : at+c.in]
}

func sigmoid(x float32) float32 { return float32(1 / (1 + math.Exp(-float64(x)))) }

func tanh(x float32) float32 { return float32(math.Tanh(float64(x))) }
