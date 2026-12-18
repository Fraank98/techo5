package jarvisv6

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"

	"github.com/Fraank98/jarvis-speaker/core/tflite"
)

const primaryThreshold = .70

type network struct {
	in      *tflite.Interpreter
	shape   []int
	outputs int
}

func loadNetwork(dir, name string, shape []int, outputs int) (*network, error) {
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	model, err := tflite.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	interpreter, err := tflite.New(model)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	interpreter.ResizeInput(0, shape)
	if interpreter.Input(0).Type != tflite.Float32 || interpreter.Output(0).Type != tflite.Float32 {
		return nil, fmt.Errorf("%s: V6 requires float32 tensors", name)
	}
	// Dynamic models expose only their initial output allocation here; run
	// validates the real shape after every Invoke.
	return &network{in: interpreter, shape: shape, outputs: outputs}, nil
}

func (n *network) run(input []float32) ([]float32, error) {
	if len(input) != len(n.in.Input(0).F32) {
		return nil, fmt.Errorf("V6 input length %d, want %d", len(input), len(n.in.Input(0).F32))
	}
	n.in.ResizeInput(0, n.shape)
	copy(n.in.Input(0).F32, input)
	if err := n.in.Invoke(); err != nil {
		return nil, err
	}
	output := n.in.Output(0).F32
	if len(output) != n.outputs {
		return nil, fmt.Errorf("V6 output length %d, want %d", len(output), n.outputs)
	}
	return append([]float32(nil), output...), nil
}

type conversationVerifier struct {
	prefix, mel, embedding, head *network
	history                      *pcmHistory
	end                          int64
}

func (v *conversationVerifier) score() (float32, float32, error) {
	window, err := v.history.read(v.end)
	if err != nil {
		return 0, 0, err
	}
	return v.infer(window)
}

// The embedding network has a 76-row receptive field and a stride of 8.
// One contiguous input yields all six vectors without recomputing the
// overlapping rows. The conversation head expects the newest vector first.
const embeddingRows = 76 + 5*8

const (
	prefixRows = 200 - embeddingRows
	melSamples = 480 + 160*embeddingRows
)

// Each mel row advances 160 samples. The two transforms share 480 samples.
// The model floors every bin at the loudest bin minus 80 dB, so even the
// 84 rows outside the embedding can affect it. Restore that global floor.
func (v *conversationVerifier) melTail(input []float32) ([]float32, error) {
	var prefix []float32
	var prefixErr error
	done := make(chan struct{})
	go func() {
		prefix, prefixErr = v.prefix.run(input[:480+160*prefixRows])
		close(done)
	}()
	spectrum, err := v.mel.run(input[len(input)-melSamples:])
	<-done
	if err != nil {
		return nil, err
	}
	if prefixErr != nil {
		return nil, prefixErr
	}
	floor := slices.Max(prefix) - 80
	for i := range spectrum {
		spectrum[i] = max(spectrum[i], floor)
	}
	return spectrum, nil
}

func (v *conversationVerifier) embed(spectrum []float32) ([]float32, error) {
	features, err := v.embedding.run(spectrum[len(spectrum)-embeddingRows*32:])
	if err != nil {
		return nil, err
	}
	for i := range 3 {
		for j := range 96 {
			a, b := i*96+j, (5-i)*96+j
			features[a], features[b] = features[b], features[a]
		}
	}
	return features, nil
}

func (v *conversationVerifier) infer(window []int16) (float32, float32, error) {
	if len(window) != historySamples {
		return 0, 0, fmt.Errorf("V6 conversation window is %d samples", len(window))
	}
	sum := 0.0
	for i := 16000; i < 32000; i++ {
		sum += float64(window[i]) * float64(window[i])
	}
	gain := float32(max(.25, min(6., 1300./max(1., math.Sqrt(sum/16000.)))))
	input := make([]float32, 480+historySamples)
	for i, sample := range window {
		input[480+i] = float32(sample) * gain
	}
	spectrum, err := v.melTail(input)
	if err != nil {
		return 0, 0, err
	}
	for i := range spectrum {
		spectrum[i] = spectrum[i]/10 + 2
	}
	features, err := v.embed(spectrum)
	if err != nil {
		return 0, 0, err
	}
	scores, err := v.head.run(features)
	if err != nil {
		return 0, 0, err
	}
	return scores[0], scores[1], nil
}

// Detector is one Italian V6 streaming wake-word pipeline. Process is not
// concurrent-safe; TECHO5's wake backend supplies ordered microphone frames.
type Detector struct {
	pending, accepted           Match
	primary, phonetic, temporal *network
	front                       *featureFront
	history                     *pcmHistory
	proof                       *conversationVerifier
	phoneticGate                phoneticGate
	conversationGate            *conversationGate
	recent                      [5]float32
	scores                      int
	lastCandidate               int64
	near                        attempt
}

func New(dir string) (*Detector, error) {
	if err := checkFrontend(); err != nil {
		return nil, err
	}
	primary, err := loadNetwork(dir, "micro_music_v2.tflite", []int{1, 60, 40}, 1)
	if err != nil {
		return nil, err
	}
	phonetic, err := loadNetwork(dir, "phonetic_v3.tflite", []int{1, 60, 40}, 1)
	if err != nil {
		return nil, err
	}
	temporal, err := loadNetwork(dir, "temporal_v1.tflite", []int{1, 60, 40}, 2)
	if err != nil {
		return nil, err
	}
	prefix, err := loadNetwork(dir, "melspectrogram.tflite", []int{1, 480 + 160*prefixRows}, prefixRows*32)
	if err != nil {
		return nil, err
	}
	mel, err := loadNetwork(dir, "melspectrogram.tflite", []int{1, melSamples}, embeddingRows*32)
	if err != nil {
		return nil, err
	}
	embedding, err := loadNetwork(dir, "embedding_model.tflite", []int{1, embeddingRows, 32, 1}, 6*96)
	if err != nil {
		return nil, err
	}
	conversation, err := loadNetwork(dir, "conversation_v6.tflite", []int{1, 6, 96}, 2)
	if err != nil {
		return nil, err
	}
	d := &Detector{primary: primary, phonetic: phonetic, temporal: temporal,
		front: newFeatureFront(), history: newPCMHistory(), lastCandidate: -100}
	d.conversationGate = newConversationGate()
	d.proof = &conversationVerifier{prefix: prefix, mel: mel, embedding: embedding, head: conversation, history: d.history}
	if err := d.selfCheck(); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *Detector) selfCheck() error {
	// The primary and phonetic graphs still run on silence during a real warm-up.
	if _, err := d.primary.run(make([]float32, 60*40)); err != nil {
		return fmt.Errorf("primary self-check: %w", err)
	}
	if _, err := d.phonetic.run(make([]float32, 60*40)); err != nil {
		return fmt.Errorf("phonetic self-check: %w", err)
	}
	fixed := make([]float32, 60*40)
	for i := range fixed {
		fixed[i] = float32((i*17)%97) * .25
	}
	output, err := d.temporal.run(fixed)
	if err != nil {
		return fmt.Errorf("temporal self-check: %w", err)
	}
	if math.Abs(float64(output[0]+1.9699099)) > .003 || math.Abs(float64(output[1]-.03781243)) > .001 {
		return fmt.Errorf("temporal self-check: got %v", output)
	}
	window := make([]int16, historySamples)
	for i := range window {
		window[i] = int16((i*113)%4001 - 2000)
	}
	embedding, dialogue, err := d.proof.infer(window)
	if err != nil {
		return fmt.Errorf("conversation self-check: %w", err)
	}
	if math.Abs(float64(embedding)+3.266481) > .02 || math.Abs(float64(dialogue)-7.406584) > .08 {
		return fmt.Errorf("conversation self-check: embedding=%f dialogue=%f", embedding, dialogue)
	}
	return nil
}

func (d *Detector) temporalAt(age int) (float32, error) {
	output, err := d.temporal.run(d.front.input(age))
	if err != nil {
		return 0, err
	}
	d.near.timed(output[0])
	return output[0], nil
}

// peaked measures the second ending at a new primary peak of an attempt.
func (d *Detector) peaked(end int64) {
	pcm, err := d.history.read(end)
	if err != nil {
		return
	}
	var measured Diagnosis
	measured.measure(pcm[historySamples-16000:])
	clear(pcm)
	best := &d.near.best
	best.RMSDBFS, best.CrestDB = measured.RMSDBFS, measured.CrestDB
	best.ActiveMS, best.ZeroCrossingRate = measured.ActiveMS, measured.ZeroCrossingRate
}

// Process consumes ordered PCM and returns the primary mean, a V6 hit and whether
// the primary window is ready. A hit has a score of one for TECHO5's outer
// threshold/peak handling; all other scores are the actual primary mean.
func (d *Detector) Process(frame []int16) (float64, Hit, bool, error) {
	d.history.append(frame)
	ends := d.front.process(frame)
	ready := false
	latest := float64(0)
	accepted := HitNone
	for _, end := range ends {
		if d.front.filled < 60 {
			continue
		}
		primary, err := d.primary.run(d.front.input(0))
		if err != nil {
			return 0, HitNone, ready, err
		}
		copy(d.recent[:], d.recent[1:])
		d.recent[4] = primary[0]
		if d.scores < 5 {
			d.scores++
		}
		ready = true
		sum := float32(0)
		for _, score := range d.recent {
			sum += score
		}
		mean := float64(sum / 5)
		latest = mean
		if d.scores < 5 {
			continue
		}
		if d.near.begin(mean) {
			d.peaked(end)
		}
		above := mean >= primaryThreshold
		tick := d.front.count - 64
		candidate := above && tick-d.lastCandidate >= 100
		if candidate {
			d.lastCandidate = tick
		}
		phonetic, err := d.phonetic.run(d.front.input(0))
		if err != nil {
			return 0, HitNone, true, err
		}
		verified, err := d.phoneticGate.observe(phonetic[0], mean, above, candidate, d.temporalAt)
		if err != nil {
			return 0, HitNone, true, err
		}
		d.proof.end = end
		hit, err := d.conversationGate.observe(mean, d.phoneticGate.latestMean(), verified, d.temporalAt,
			witnessed{d.proof, &d.near})
		if err != nil {
			return 0, HitNone, true, err
		}
		if hit == HitNone {
			d.near.end(mean, d.phoneticGate.latestMean(), verified)
		} else {
			d.near.accepted()
			switch hit {
			case HitPrimary:
				d.accepted = d.phoneticGate.match
			case HitRecheck:
				d.accepted = d.pending
				d.accepted.TemporalAgeMS += 80
			case HitRescue:
				d.accepted = d.conversationGate.rescueMatch
			}
			accepted = hit
			latest = 1
		}
		if verified && d.conversationGate.retryAt == d.conversationGate.tick+4 {
			d.pending = d.phoneticGate.match
		}
	}
	return latest, accepted, ready, nil
}
