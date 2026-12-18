package jarvisv6

import "testing"

func tick(a *attempt, primary, phonetic float64, verified bool) {
	a.begin(primary)
	a.end(primary, phonetic, verified)
}

func TestAttemptKeepsItsPeakAndSettlesOnce(t *testing.T) {
	var a attempt
	a.timed(.9)
	for _, primary := range []float64{.2, .55, .62, .58} {
		tick(&a, primary, .3, false)
	}
	a.timed(.2)
	a.timed(.45)
	a.timed(.3)
	if _, ok := a.take(); ok {
		t.Fatal("an attempt still above the floor was handed over")
	}
	for range attemptQuiet {
		tick(&a, .1, .7, false)
	}
	got, ok := a.take()
	if !ok || got.Primary != .62 || got.Phonetic != .7 || !got.Timed || got.Temporal != .45 || got.Scored {
		t.Fatalf("wrong attempt: %+v, %v", got, ok)
	}
	if got.Why() != "primary" {
		t.Fatalf("a primary peak under the threshold was blamed on %q", got.Why())
	}
	if _, again := a.take(); again {
		t.Fatal("the same attempt was handed over twice")
	}
	tick(&a, .8, .9, true)
	a.scored(-4, 3)
	for range attemptQuiet {
		tick(&a, .1, 0, false)
	}
	if next, ok := a.take(); !ok || next.Primary != .8 || next.Timed || next.Embedding != -4 || next.Why() != "conversation" {
		t.Fatalf("the next attempt kept the last one's evidence: %+v, %v", next, ok)
	}
}

func TestTheRestOfAnAcceptedWordIsNotAnAttempt(t *testing.T) {
	var a attempt
	tick(&a, .9, .9, true)
	a.accepted()
	for range attemptHold - attemptQuiet {
		tick(&a, .9, .9, false)
	}
	for range attemptQuiet {
		tick(&a, .1, 0, false)
	}
	if got, ok := a.take(); ok {
		t.Fatalf("the tail of an accepted word was reported as rejected: %+v", got)
	}
	tick(&a, .6, 0, false)
	for range attemptQuiet {
		tick(&a, .1, 0, false)
	}
	if _, ok := a.take(); !ok {
		t.Fatal("a word after the hold was not reported")
	}
}

func TestSustainedSoundEndsAnAttempt(t *testing.T) {
	var a attempt
	for range attemptLongest - 1 {
		tick(&a, .6, 0, false)
	}
	if _, ok := a.take(); ok {
		t.Fatal("ended early")
	}
	tick(&a, .6, 0, false)
	if _, ok := a.take(); !ok {
		t.Fatal("sound that never fell under the floor was never reported")
	}
}

func TestAttemptNamesTheFirstGateNotPassed(t *testing.T) {
	passed := Diagnosis{Match: Match{Primary: .8, Phonetic: .9}}
	for want, a := range map[string]Attempt{
		"primary":      {Diagnosis: Diagnosis{Match: Match{Primary: .69, Phonetic: .9}}},
		"phonetic":     {Diagnosis: Diagnosis{Match: Match{Primary: .8, Phonetic: .85}}},
		"temporal":     {Diagnosis: Diagnosis{Match: Match{Primary: .8, Phonetic: .9, Temporal: .4}}, Timed: true},
		"window":       {Diagnosis: passed},
		"held":         {Diagnosis: passed, Verified: true},
		"conversation": {Diagnosis: passed, Verified: true, Scored: true},
	} {
		if got := a.Why(); got != want {
			t.Errorf("%+v blamed on %q, want %q", a, got, want)
		}
	}
}
