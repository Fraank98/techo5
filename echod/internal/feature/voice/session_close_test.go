package voice

import (
	"slices"
	"testing"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/speaker"
)

func watchCloseTone(t *testing.T) (*watcher, *int) {
	t.Helper()
	w := newWatcher(t, config.OnHA{})
	slot := config.Set().Wake(0)
	if err := slot.Tone(config.ToneDing); err != nil {
		t.Fatal(err)
	}
	if err := slot.FollowUp(0); err != nil {
		t.Fatal(err)
	}
	return w, countCloseTones(t, w.conversation)
}

func countCloseTones(t *testing.T, c *conversation) *int {
	t.Helper()
	was := playCloseChime
	t.Cleanup(func() { playCloseChime = was })
	var played int
	playCloseChime = func(_ *speaker.Driver, notes []speaker.Note) {
		played++
		want := []speaker.Note{{Freq: 1175, Ms: 60}, {Freq: 784, Ms: 90}}
		if !slices.Equal(notes, want) {
			t.Errorf("closing notes = %v, want %v", notes, want)
		}
		if c.Busy() || c.holding {
			t.Errorf("chimed before releasing the turn: phase %s, holding %v", c.Phase(), c.holding)
		}
	}
	return &played
}

func TestSessionCloseChimesOnceAfterTheLastReply(t *testing.T) {
	w, played := watchCloseTone(t)
	w.handle(event{kind: evStart, woke: true, at: w.at})
	w.enter(phaseReplying)
	w.handle(event{kind: evPlayed})
	w.handle(event{kind: evPlayed})
	if *played != 1 || w.Busy() {
		t.Fatalf("chimed %d times, phase %s; want one chime and idle", *played, w.Phase())
	}
	if want := w.at.Add(150*time.Millisecond + speaker.HardwareTail); !w.quietSince().Equal(want) {
		t.Errorf("wake history can reach back to %v, want %v after the tone and its tail", w.quietSince(), want)
	}
}

func TestSessionCloseChimesWhenAFollowUpHearsNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  event
	}{
		{"local silence timer", event{kind: evTimeout}},
		{"Home Assistant no text", event{kind: evError, code: errNoText}},
		{"run ended without text", event{kind: evRunEnd}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, played := watchCloseTone(t)
			if !w.start(nextTurn{slot: 0, followUp: true}) {
				t.Fatal("follow-up did not open")
			}
			w.handle(tc.end)
			if *played != 1 || w.Busy() {
				t.Errorf("chimed %d times, phase %s; want one chime and idle", *played, w.Phase())
			}
		})
	}
}

func TestSessionCloseIsSilentBetweenReplyAndFollowUp(t *testing.T) {
	for _, name := range []string{"slot follow-up", "pipeline asks a question"} {
		t.Run(name, func(t *testing.T) {
			w, played := watchCloseTone(t)
			w.handle(event{kind: evStart, woke: true, at: w.at})
			w.enter(phaseReplying)
			if name == "slot follow-up" {
				if err := config.Set().Wake(0).FollowUp(5); err != nil {
					t.Fatal(err)
				}
			} else {
				w.handle(event{kind: evContinue})
			}
			w.handle(event{kind: evPlayed})
			if *played != 0 || w.Phase() != phaseListening || !w.followUp {
				t.Errorf("chimed %d times, phase %s, follow-up %v; want listening again without a closing chime",
					*played, w.Phase(), w.followUp)
			}
		})
	}
}

func TestSessionCloseLeavesStopWordAndActionButtonToCancelSound(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(*Voice)
	}{
		{"stop word over a reply", (*Voice).Interrupt},
		{"action button", (*Voice).Action},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, played := watchCloseTone(t)
			w.handle(event{kind: evStart, woke: true, at: w.at})
			w.enter(phaseReplying)
			tc.stop(&Voice{turn: w.conversation})
			w.handle(awaitValue(t, w.events))
			if *played != 0 || w.Busy() {
				t.Errorf("chimed %d times, phase %s; want idle without a second sound", *played, w.Phase())
			}
		})
	}
}

func TestSessionCloseIsSilentWhenAWakeWordTakesOver(t *testing.T) {
	w, played := watchCloseTone(t)
	wakes := countChimes(t)
	w.handle(event{kind: evStart, woke: true, at: w.at})
	w.enter(phaseReplying)
	w.handle(event{kind: evStart, woke: true, at: w.at})
	w.handle(event{kind: evRunEnd})
	if *played != 0 || *wakes != 2 || w.Phase() != phaseListening {
		t.Errorf("closing chimes %d, wake chimes %d, phase %s; want just the two wakes and listening",
			*played, *wakes, w.Phase())
	}
}

func TestSessionCloseIsSilentWhenCasaVoiceYieldsOrLosesTransport(t *testing.T) {
	for _, from := range []phase{phaseListening, phaseReplying} {
		t.Run(from.String(), func(t *testing.T) {
			c, session := liveEdge(t)
			played := countCloseTones(t, c)
			c.followUp = true
			c.enter(from)

			// A relay closed by the service presents the same event as a lost connection.
			session.events <- map[string]any{"type": "transport.closed"}
			pumpUntil(t, c, evRunEnd)
			if from == phaseReplying {
				if c.Phase() != phaseReplying {
					t.Fatal("transport close cut off the reply before it drained")
				}
				c.handle(event{kind: evPlayed})
			}
			assertReleased(t, c, session)
			if *played != 0 {
				t.Errorf("chimed %d times, want silent", *played)
			}
		})
	}
}

func TestSessionCloseIsSilentWithWakeToneNone(t *testing.T) {
	w, played := watchCloseTone(t)
	slot := config.Set().Wake(0)
	if err := slot.Tone(config.ToneNone); err != nil {
		t.Fatal(err)
	}
	if err := slot.FollowUpTone(config.ToneRise); err != nil {
		t.Fatal(err)
	}
	if !w.start(nextTurn{slot: 0, followUp: true}) {
		t.Fatal("follow-up did not open")
	}
	w.handle(event{kind: evTimeout})
	if *played != 0 || w.Busy() {
		t.Errorf("chimed %d times, phase %s; want silent and idle", *played, w.Phase())
	}
}

func TestSessionCloseIsSilentInQuietHours(t *testing.T) {
	w, played := watchCloseTone(t)
	h := time.Now().Hour()
	if err := config.Set().Speaker().QuietHours(config.FormatWindow((h+23)%24*60, (h+2)%24*60)); err != nil {
		t.Fatal(err)
	}
	w.handle(event{kind: evStart, woke: true, at: w.at})
	w.enter(phaseReplying)
	w.handle(event{kind: evPlayed})
	if *played != 0 || w.Busy() {
		t.Errorf("chimed %d times, phase %s; want silent and idle", *played, w.Phase())
	}
}

func TestSessionCloseLeavesFailuresToFailureSound(t *testing.T) {
	w, played := watchCloseTone(t)
	w.handle(event{kind: evStart, woke: true, at: w.at})
	got := shownStates(t)
	w.handle(event{kind: evTimeout})
	if last := lastShown(t, got); *played != 0 || w.Busy() || last.Failed != FailedTimeout {
		t.Errorf("chimed %d times, phase %s, failure %q; want idle, timeout and no closing chime",
			*played, w.Phase(), last.Failed)
	}
}
