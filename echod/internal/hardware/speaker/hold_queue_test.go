package speaker

import (
	"context"
	"encoding/binary"
	"math"
	"testing"
)

// lastPlayed fills one period, with a track in the bed at level bed (0 for none), and returns its last
// sample, which is where a change of level across the period has arrived.
func lastPlayed(p *Player, bed int16) float64 {
	p.bed = nil
	if bed != 0 {
		p.bed = make([]int16, period*Channels)
		for i := range p.bed {
			p.bed[i] = bed
		}
	}
	buf := make([]byte, period*Channels*2)
	p.fill(buf)
	return float64(int16(binary.LittleEndian.Uint16(buf[len(buf)-2:])))
}

func replyOf(periods int) []int16 {
	s := make([]int16, periods*period*Channels)
	for i := range s {
		s[i] = 2000
	}
	return s
}

func TestAHeldReplyWaitsWhereItIsAndComesBackSoftly(t *testing.T) {
	p := &Player{}
	p.volume.Store(math.Float32bits(1))
	p.pending = replyOf(100)
	full := lastPlayed(p, 0)

	p.HoldQueue(true)
	if got := lastPlayed(p, 0); got > full/100 {
		t.Fatalf("a reply held, a period on: %g of %g", got, full)
	}
	waiting := p.Queued()
	track := lastPlayed(p, 500)
	if track <= 0 || track >= full/2 {
		t.Fatalf("the track under a held reply came out at %g, the reply being %g", track, full)
	}
	if got := lastPlayed(p, 0); got != 0 {
		t.Fatalf("a held reply sounded: %g", got)
	}
	if got := p.Queued(); got != waiting {
		t.Fatalf("%d frames of a held reply were played, of %d waiting", waiting-got, waiting)
	}

	p.HoldQueue(false)
	if got := lastPlayed(p, 0); got <= 0 || got > full/20 {
		t.Fatalf("the reply came back at %g of %g a period after the hold ended", got, full)
	}
	if got := p.Queued(); got != waiting-period {
		t.Fatalf("the reply did not go on from where it was: %d frames waiting, want %d", got, waiting-period)
	}
	got := 0.0
	for range Rate/2/period + 2 {
		got = lastPlayed(p, 0)
	}
	if math.Abs(got-full) > 1 {
		t.Errorf("the reply half a second after the hold ended: %g, want %g", got, full)
	}
}

func TestAHoldNobodyEndsEndsItself(t *testing.T) {
	p := &Player{}
	p.volume.Store(math.Float32bits(1))
	p.pending = replyOf(4)
	p.HoldQueue(true)
	for range queueHoldLongest {
		lastPlayed(p, 0)
	}
	if !p.queueHold.Load() || p.Queued() == 0 {
		t.Fatal("the hold ended before its time")
	}
	lastPlayed(p, 0)
	lastPlayed(p, 0)
	if p.queueHold.Load() || p.Queued() != 2*period {
		t.Fatalf("a reply held for good: held=%v with %d frames waiting", p.queueHold.Load(), p.Queued())
	}
}

func TestAHoldLastsNoLongerThanWhatWasBeingSaid(t *testing.T) {
	d := driver()
	d.HoldSpeech(true)
	if d.p.queueHold.Load() {
		t.Fatal("held with nothing being said")
	}

	said := make(chan struct{})
	c := d.Claim("reply", func(ctx context.Context, _ *Player) error {
		select {
		case <-said:
		case <-ctx.Done():
		}
		return nil
	})
	d.HoldSpeech(true)
	if !d.p.queueHold.Load() {
		t.Fatal("a reply asked to wait was not held")
	}
	close(said)
	waitFor(t, c)
	if d.p.queueHold.Load() {
		t.Fatal("what is said next would not play")
	}
}
