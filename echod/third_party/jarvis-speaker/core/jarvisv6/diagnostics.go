package jarvisv6

import "math"

// Match keeps the evidence used by the winning path, not the last score
// evaluated. A rescue uses the center peak and best phonetic mean in 9 ticks.
type Match struct {
	Primary, Phonetic float64
	Temporal          float32
	TemporalAgeMS     int
}

type Diagnosis struct {
	Match
	Embedding, Dialogue float32
	RMSDBFS, CrestDB    float64
	ActiveMS            int
	ZeroCrossingRate    float64
}

// Measure only the second ending at the accepted feature. A short impact
// can have a large peak but very few active frames. None of these metrics
// are decision thresholds or inputs to the detector.
func (s *Diagnosis) measure(pcm []int16) {
	var energies [50]int64
	var sum, loudest int64
	var peak, changes int
	for i, v := range pcm {
		x := int(v)
		peak = max(peak, x, -x)
		energies[i/320] += int64(x) * int64(x)
		if i > 0 && (pcm[i-1] < 0) != (v < 0) {
			changes++
		}
	}
	for _, e := range energies {
		sum += e
		loudest = max(loudest, e)
	}
	for _, e := range energies {
		if e > 0 && e*100 >= loudest {
			s.ActiveMS += 20
		}
	}
	rms := max(1., math.Sqrt(float64(sum)/16000))
	s.RMSDBFS = 20 * math.Log10(rms/32768)
	s.CrestDB = 20 * math.Log10(float64(max(1, peak))/rms)
	s.ZeroCrossingRate = float64(changes) / 15999
}

// Diagnose is called by the worker immediately after a hit, before more PCM
// arrives. The window ends at the decision, not at the later chime.
func (d *Detector) Diagnose() (Diagnosis, []int16, error) {
	pcm, err := d.history.read(d.proof.end)
	if err != nil {
		return Diagnosis{}, nil, err
	}
	s := Diagnosis{Match: d.accepted, Embedding: d.conversationGate.embedding, Dialogue: d.conversationGate.dialogue}
	s.measure(pcm[historySamples-16000:])
	return s, pcm, nil
}
