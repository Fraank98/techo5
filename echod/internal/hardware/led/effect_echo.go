package led

import (
	"math"
	"sync"
	"sync/atomic"
	"time"
)

// Echo Plus is the ring of the Echo Plus speaker running Jarvis, so the Cannoli says each step of a Casa
// Voice conversation the way that speaker does: one color per step, from its default theme (LightTheme.java
// in jarvis-speaker). Unlike the other effects it does not follow the turn's phase: the conversation
// engine's own state drives it (SetEchoPhase), because that is what the Echo Plus ring shows.

// EchoPhase is the step of a Casa Voice conversation the ring is showing.
type EchoPhase int32

const (
	EchoIdle EchoPhase = iota
	EchoConnecting
	EchoListening
	EchoUserSpeaking
	EchoThinking
	EchoSpeaking
)

// echoPlus is the colors of the steps, in the order of the phases after idle: connecting orange, listening
// blue, the user speaking cyan, thinking violet, speaking green.
var echoPlus = Palette{
	{0xff, 0x78, 0x00},
	{0x00, 0x64, 0xff},
	{0x00, 0xd7, 0xff},
	{0x99, 0x4d, 0xff},
	{0x00, 0xd2, 0x96},
}

// echoShare is each step's brightness as a share of the ring's full brightness, and echoPulses which of
// them breathe. The voice's own step follows the speaker instead.
var (
	echoShare  = [...]float64{0.12, 0.15, 0.18, 0.15, 0.20}
	echoPulses = [...]bool{true, false, false, true, false}
)

// echoScale puts the Echo Plus's levels on this ring. Its modules sit behind fabric that spreads and
// dims them, and at the Echo Plus's own numbers the ring read as off in the room (2026-12-08): the
// connecting step's breath took a twelfth of full brightness down to a twenty-fifth of it. The steps
// keep the Echo Plus's ratios to each other; only the level is this device's.
const echoScale = 3.5

const (
	// The voice's envelope rises in 40 ms and falls in 420 ms, and moves the speaking color between 15%
	// and 100% of its brightness.
	echoAttack   = 40 * time.Millisecond
	echoRelease  = 420 * time.Millisecond
	echoMinLevel = 0.15

	// echoFullScale is the RMS of a reply's samples that counts as the loudest.
	echoFullScale = 8000.0
)

var (
	echoPhase atomic.Int32

	echoMu    sync.Mutex
	echoLevel float64
	echoAt    time.Time
)

// SetEchoPhase says which step the Echo Plus effect shows. Leaving the speaking step drops the voice's level.
func SetEchoPhase(p EchoPhase) {
	if EchoPhase(echoPhase.Swap(int32(p))) == EchoSpeaking && p != EchoSpeaking {
		echoMu.Lock()
		echoLevel = 0
		echoMu.Unlock()
	}
}

// FeedEchoLevel moves the voice's envelope toward the loudness of a chunk of reply audio (16-bit
// little-endian mono), as it is played.
func FeedEchoLevel(pcm []byte) {
	n := len(pcm) / 2
	if n == 0 {
		return
	}
	var sum float64
	for i := 0; i < n; i++ {
		s := float64(int16(uint16(pcm[2*i]) | uint16(pcm[2*i+1])<<8))
		sum += s * s
	}
	target := math.Min(math.Sqrt(sum/float64(n))/echoFullScale, 1)

	echoMu.Lock()
	defer echoMu.Unlock()
	now := time.Now()
	echoLevel = envelope(echoLevel, target, now.Sub(echoAt))
	echoAt = now
}

// envelope moves level toward target over dt, rising at the attack and falling at the release.
func envelope(level, target float64, dt time.Duration) float64 {
	tau := echoRelease
	if target > level {
		tau = echoAttack
	}
	return target + (level-target)*math.Exp(-float64(dt)/float64(tau))
}

// echoVoice is the voice's level now: the last chunk's envelope, falling as the time since it passes.
func echoVoice() float64 {
	echoMu.Lock()
	defer echoMu.Unlock()
	return envelope(echoLevel, 0, time.Since(echoAt))
}

// echo shows the step SetEchoPhase gave it. A turn that has not been given one yet shows connecting, since
// the effect only runs while a turn is open.
func echo(p Palette) Frame {
	return func(elapsed time.Duration) []Color {
		step := max(int(echoPhase.Load()), int(EchoConnecting)) - int(EchoConnecting)
		f := min(echoShare[step]*echoScale, 1)
		switch {
		case EchoPhase(step)+EchoConnecting == EchoSpeaking:
			f *= echoMinLevel + (1-echoMinLevel)*echoVoice()
		case echoPulses[step]:
			f *= 0.25 + 0.75*(1+math.Sin(float64(elapsed.Milliseconds())*math.Pi/1000))/2
		}
		c := scale(p[step], f)
		out := make([]Color, Segments)
		for i := range out {
			out[i] = c
		}
		return out
	}
}
