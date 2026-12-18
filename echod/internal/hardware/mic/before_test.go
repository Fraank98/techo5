package mic

import (
	"bufio"
	"os/exec"
	"slices"
	"testing"
)

// A listener before the chain keeps what it is handed, as any other listener does: the canceller's
// buffer is written over by the next block.
func TestAListenerBeforeTheChainKeepsItsFrames(t *testing.T) {
	s := New()
	frames, stop := s.ListenBefore("test")

	fed := []int16{1, 2, 3}
	s.mu.Lock()
	s.handBefore(nil)
	s.handBefore(fed)
	fed[0] = 9
	s.mu.Unlock()

	if got := <-frames; !slices.Equal(got, []int16{1, 2, 3}) {
		t.Errorf("got %v, want the block as it was when handed on", got)
	}
	select {
	case got := <-frames:
		t.Errorf("a block with nothing playing was handed on: %v", got)
	default:
	}
	stop()
	if _, open := <-frames; open {
		t.Error("the channel stayed open after the subscription stopped")
	}
}

// What the factory chain is handed is passed on only for a block with something playing, and never
// for another helper: between replies the chain's input is the room, which Listen already gives.
func TestOnlyTheFactoryChainsInputWhilePlayingIsHandedOn(t *testing.T) {
	// cat gives every block back, which is all the canceller needs of a helper here.
	cmd := exec.Command("cat")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skip("no cat to stand in for the helper:", err)
	}
	e := &external{cmd: cmd, in: in, out: bufio.NewReader(out)}
	go func() { _ = cmd.Wait() }()
	defer e.Close()

	c := newCanceller()
	c.ext, c.engine, c.always = e, "factory", true
	path := make([]int16, FrameSamples)
	for i := range path {
		path[i] = 7
	}

	c.apply(rawFrame(0, false), path)
	if c.fed != nil {
		t.Error("handed on a block with nothing playing")
	}
	c.apply(rawFrame(1, true), path)
	if !slices.Equal(c.fed, path) {
		t.Error("the block the chain was handed while playing was not handed on")
	}
	c.always = false
	c.apply(rawFrame(2, true), path)
	if c.fed != nil {
		t.Error("handed on the input of a helper that is not the factory chain")
	}
}
