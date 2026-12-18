package jarvisv6

import "time"

// Keep 640 ms for the onset within the shorter adapter's 2750 ms lookback.
// Round down to the 20 ms feature clock. Age includes inference and queueing.
const MaxWakeAge = 2100 * time.Millisecond

// CanWake is the only wake handoff. The primary mean is diagnostic evidence,
// never a substitute for the phonetic, temporal and conversation decision.
func (h Hit) CanWake(age time.Duration) bool {
	return h >= HitPrimary && h <= HitRescue && age >= 0 && age <= MaxWakeAge
}

// Reset starts a contiguous stream after missing PCM. Keep the loaded networks
// but never let the next phrase complete a pre-gap candidate or recheck.
func (d *Detector) Reset() {
	d.front.reset()
	d.history.reset()
	d.proof.end = 0
	d.phoneticGate.reset()
	d.conversationGate.reset()
	clear(d.recent[:])
	d.scores = 0
	d.lastCandidate = -100
	d.near = attempt{}
}
