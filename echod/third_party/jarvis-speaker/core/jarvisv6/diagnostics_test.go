package jarvisv6

import (
	"math"
	"testing"
)

func TestWakeEvidenceEndsAtTheDecision(t *testing.T) {
	h := newPCMHistory()
	x := make([]int16, historySamples+160)
	for i := range x {
		if i < 16000 || i >= 32000 {
			x[i] = 32767
		}
	}
	x[31999] = -32768
	h.append(x)
	d := Detector{history: h, proof: &conversationVerifier{end: 32000}, conversationGate: newConversationGate()}
	info, window, err := d.Diagnose()
	if err != nil {
		t.Fatal(err)
	}
	if window[31999] != -32768 || info.ActiveMS != 20 || math.Abs(info.CrestDB-10*math.Log10(16000)) > 1e-6 || info.ZeroCrossingRate != 1./15999 {
		t.Fatalf("impulse mixed with neighboring audio: %+v", info)
	}
	h.reset()
	if _, _, err := d.Diagnose(); err == nil {
		t.Fatal("pre-gap window survived a reset")
	}
}

func TestWakeAcoustics(t *testing.T) {
	x := make([]int16, 16000)
	var silence, tone Diagnosis
	silence.measure(x)
	if silence.ActiveMS != 0 || silence.CrestDB != 0 || math.IsInf(silence.RMSDBFS, 0) {
		t.Fatalf("unexpected silence: %+v", silence)
	}
	for i := range x {
		x[i] = int16(1000 - 2000*(i%2))
	}
	tone.measure(x)
	if tone.ActiveMS != 1000 || tone.CrestDB != 0 || tone.ZeroCrossingRate != 1 || math.Abs(tone.RMSDBFS+30.309) > .001 {
		t.Fatalf("unexpected tone: %+v", tone)
	}
}

func TestTemporalEvidenceUsesWinningWindow(t *testing.T) {
	var g phoneticGate
	for range 9 {
		if _, err := g.observe(.95, .1, false, false, nil); err != nil {
			t.Fatal(err)
		}
	}
	verified, err := g.observe(.2, .9, true, true, func(age int) (float32, error) {
		if age == 2 {
			return .7, nil
		}
		return .2, nil
	})
	if err != nil || !verified || g.match.TemporalAgeMS != 40 || g.match.Temporal != .7 || g.match.Phonetic < .94 {
		t.Fatalf("wrong confirmation evidence: %+v, %v", g.match, err)
	}
}
