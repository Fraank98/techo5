package jarvisv6

const (
	// attemptFloor is the primary mean from which a word that was not accepted is worth a record.
	attemptFloor = .50
	// attemptQuiet is how many ticks under the floor end an attempt: 300 ms.
	attemptQuiet = 15
	// attemptLongest ends an attempt that never falls under the floor, such as sustained music: 2 s.
	attemptLongest = 100
	// attemptHold is how long after a wake nothing is an attempt: the rest of the accepted word
	// still scores high and cannot wake again for these 2 s.
	attemptHold = 100
)

// Attempt is the best evidence of a word that came close and did not wake. Primary and Phonetic
// are the peaks of their five-tick means; the acoustic measures are those of the second ending at
// the primary peak. It is a record for the log: nothing in it feeds a decision.
type Attempt struct {
	Diagnosis
	// Verified says the phonetic and temporal gate passed, Timed that the temporal model was
	// asked at all, Scored that the conversation models were.
	Verified, Timed, Scored bool
}

// Why names the first gate the attempt did not pass.
func (a Attempt) Why() string {
	switch {
	case a.Primary < primaryThreshold:
		return "primary"
	case a.Verified && a.Scored:
		return "conversation"
	case a.Verified:
		return "held"
	case a.Phonetic < phoneticThreshold:
		return "phonetic"
	case a.Timed && float64(a.Temporal) < temporalThreshold:
		return "temporal"
	}
	return "window"
}

type attempt struct {
	best               Attempt
	ticks, quiet, hold int
	open, settled      bool
}

func (a *attempt) accepted() { *a = attempt{hold: attemptHold} }

// begin runs before the gates, so that what they ask of the temporal and conversation models
// lands in the attempt this tick belongs to. It reports a new primary peak.
func (a *attempt) begin(primary float64) bool {
	if a.hold > 0 {
		a.hold--
		return false
	}
	if primary < attemptFloor {
		return false
	}
	if !a.open {
		*a = attempt{open: true}
	}
	a.quiet = 0
	if primary <= a.best.Primary {
		return false
	}
	a.best.Primary = primary
	return true
}

func (a *attempt) timed(value float32) {
	if a.open && (!a.best.Timed || value > a.best.Temporal) {
		a.best.Temporal, a.best.Timed = value, true
	}
}

func (a *attempt) scored(embedding, dialogue float32) {
	if a.open {
		a.best.Embedding, a.best.Dialogue, a.best.Scored = embedding, dialogue, true
	}
}

// end runs after the gates of a tick that did not wake.
func (a *attempt) end(primary, phonetic float64, verified bool) {
	if !a.open {
		return
	}
	a.ticks++
	a.best.Phonetic = max(a.best.Phonetic, phonetic)
	a.best.Verified = a.best.Verified || verified
	if primary < attemptFloor {
		a.quiet++
	}
	if a.quiet >= attemptQuiet || a.ticks >= attemptLongest {
		a.open, a.settled = false, true
	}
}

func (a *attempt) take() (Attempt, bool) {
	if !a.settled {
		return Attempt{}, false
	}
	a.settled = false
	return a.best, true
}

type witnessed struct {
	*conversationVerifier
	near *attempt
}

func (w witnessed) score() (float32, float32, error) {
	embedding, dialogue, err := w.conversationVerifier.score()
	if err == nil {
		w.near.scored(embedding, dialogue)
	}
	return embedding, dialogue, err
}

// Rejected returns a word that came close and was not accepted, once it has passed.
func (d *Detector) Rejected() (Attempt, bool) { return d.near.take() }
