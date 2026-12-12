package voice

import (
	"testing"

	"github.com/HuskerMinion/techo5/echod/internal/hardware/mic"
)

// The levels frames are made at. All but echoLevel are loud; levelEars takes voiceLevel for a sure
// voice, softLevel for a likely one and the rest for none.
const (
	echoLevel  = 60
	noiseLevel = 1500
	softLevel  = 1800
	voiceLevel = 2000
)

var openingFrames = samplesIn(replyOpening) / mic.FrameSamples

type levelEars struct{ sounds int }

func (e *levelEars) Reset() { e.sounds++ }

func (e *levelEars) Step(pcm []int16) float32 {
	switch pcm[len(pcm)-1] {
	case voiceLevel:
		return 0.9
	case softLevel:
		return 0.6
	}
	return 0.1
}

// soundingReply puts the reply's sounding and the voice detector in the test's hands.
func soundingReply(t *testing.T) (*bool, *levelEars) {
	sounding, ears := false, &levelEars{}
	was, made := replySounding, newVoiceDetector
	replySounding = func() bool { return sounding }
	newVoiceDetector = func() voiceDetector { return ears }
	t.Cleanup(func() { replySounding, newVoiceDetector = was, made })
	return &sounding, ears
}

func frameAt(level int) []int16 {
	pcm := make([]int16, mic.FrameSamples)
	for i := range pcm {
		pcm[i] = int16(level)
	}
	return pcm
}

// heard feeds frames at a level and returns what they settled, in order, and how many frames of
// what was sent were louder than the reply alone.
func heard(o *overReply, frames, level int) (settled []overHeard, loud int) {
	for range frames {
		send, h := o.filter(frameAt(level), true)
		if h != overNothing {
			settled = append(settled, h)
		}
		for at := 0; at < len(send); at += mic.FrameSamples {
			if send[at] > echoLevel {
				loud++
			}
		}
	}
	return settled, loud
}

func settledAs(got []overHeard, want ...overHeard) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// pastTheOpening is a reply that has been sounding long enough for what is sent to run its usual
// distance behind the microphones.
func pastTheOpening(t *testing.T) (*overReply, *bool, *levelEars) {
	sounding, ears := soundingReply(t)
	o := &overReply{}
	*sounding = true
	heard(o, openingFrames+overReplyKept, echoLevel)
	return o, sounding, ears
}

func TestOpeningOfTheReplyIsKeptFromCasaVoice(t *testing.T) {
	sounding, _ := soundingReply(t)
	var o overReply

	if _, loud := heard(&o, 1, voiceLevel); loud != 1 {
		t.Fatal("the room was kept back with nothing playing")
	}
	*sounding = true
	if settled, loud := heard(&o, openingFrames, voiceLevel); loud != 0 || len(settled) != 0 {
		t.Fatalf("the opening of the reply was sent or weighed: %d frames, %v", loud, settled)
	}
	send, _ := o.filter(frameAt(echoLevel), true)
	if len(send) != 0 {
		t.Fatal("a frame that what is sent still runs behind was sent")
	}
	*sounding = false
	if send, _ = o.filter(frameAt(echoLevel), true); len(send) != 2*mic.FrameSamples {
		t.Fatalf("%d samples sent once the reply was over, want the frame kept and this one", len(send))
	}
	*sounding = true
	if _, loud := heard(&o, 1, voiceLevel); loud != 0 {
		t.Fatal("the opening of the next reply was sent")
	}
}

func TestANoiseOverTheReplyChangesNothingAndIsNotSent(t *testing.T) {
	o, _, ears := pastTheOpening(t)

	settled, _ := heard(o, overReplyFrames-1, noiseLevel)
	more, loud := heard(o, overReplyKept, echoLevel)
	if len(settled)+len(more) != 0 {
		t.Fatal("a knock held the reply")
	}
	if loud != 0 {
		t.Fatalf("%d frames of an unconfirmed knock reached the provider", loud)
	}

	for _, frames := range []int{40, overReplyLongest + 60} {
		settled, loud = heard(o, frames, noiseLevel)
		more, after := heard(o, overReplyQuiet+2*overReplyKept, echoLevel)
		if len(settled)+len(more) != 0 {
			t.Fatalf("%d frames of noise: settled %v %v", frames, settled, more)
		}
		if loud+after != 0 {
			t.Fatalf("%d frames of %d of noise were sent", loud+after, frames)
		}
	}
	if ears.sounds < 2 {
		t.Fatalf("the voice detector heard %d sounds from their start, want each of them", ears.sounds)
	}
	if send, _ := o.filter(frameAt(echoLevel), true); len(send) != mic.FrameSamples {
		t.Fatalf("%d samples sent for a frame of the reply alone after the noise", len(send))
	}
}

func TestUserSpeakingOverTheReplyIsSentFromTheFirstWordOnce(t *testing.T) {
	for _, said := range []struct {
		name          string
		level, frames int
	}{
		{"a clear voice", voiceLevel, overReplyVoice + overReplyTail + overReplySure},
		{"a low voice", softLevel, overReplyVoice + overReplyTail + overReplyLikely},
	} {
		t.Run(said.name, func(t *testing.T) {
			o, sounding, _ := pastTheOpening(t)

			if settled, loud := heard(o, overReplyVoice-1, said.level); len(settled) != 0 || loud != 0 {
				t.Fatalf("the first words: settled %v with %d frames sent", settled, loud)
			}
			if settled, loud := heard(o, 1, said.level); !settledAs(settled, overSound) || loud != 0 {
				t.Fatalf("a fifth of a second of voice: settled %v with %d frames sent", settled, loud)
			}
			left := said.frames - overReplyVoice
			if settled, loud := heard(o, left-1, said.level); len(settled) != 0 || loud != 0 {
				t.Fatalf("the reply held: settled %v with %d frames sent", settled, loud)
			}
			if settled, loud := heard(o, 1, said.level); !settledAs(settled, overUser) || loud != said.frames {
				t.Fatalf("the sentence going on: settled %v with %d frames sent, want all %d", settled, loud, said.frames)
			}
			if settled, loud := heard(o, 50, said.level); len(settled) != 0 || loud != 50 {
				t.Fatalf("after the user was heard: settled %v, %d of 50 frames sent", settled, loud)
			}

			*sounding = false
			heard(o, 1, echoLevel)
			*sounding = true
			heard(o, openingFrames+overReplyKept, echoLevel)
			if settled, _ := heard(o, said.frames, said.level); !settledAs(settled, overSound, overUser) {
				t.Fatalf("the user speaking over the next reply: settled %v", settled)
			}
		})
	}
}

func TestAWordAndNoMoreHoldsTheReplyWhichThenGoesOn(t *testing.T) {
	o, sounding, _ := pastTheOpening(t)

	settled, loud := heard(o, overReplyVoice+2, voiceLevel)
	if !settledAs(settled, overSound) || loud != 0 {
		t.Fatalf("a word: settled %v with %d frames of it sent", settled, loud)
	}
	// The speaker is silent for as long as the reply is held, which must not read as the reply's end.
	*sounding = false
	settled, loud = heard(o, overReplyTail+overReplySilent-3, noiseLevel)
	if len(settled) != 0 || loud != 0 {
		t.Fatalf("the reply held: settled %v with %d frames sent", settled, loud)
	}
	settled, loud = heard(o, 1, noiseLevel)
	if !settledAs(settled, overNoise) || loud != 0 {
		t.Fatalf("half a second with no voice in it: settled %v with %d frames sent", settled, loud)
	}
	*sounding = true

	settled, loud = heard(o, samplesIn(replyResumed)/mic.FrameSamples, voiceLevel)
	if len(settled) != 0 || loud != 0 {
		t.Fatalf("the reply starting again was weighed or sent: settled %v, %d frames", settled, loud)
	}
	if settled, _ = heard(o, overReplyVoice+overReplyKept, voiceLevel); !settledAs(settled, overSound) {
		t.Fatalf("a voice once the reply was going again: settled %v", settled)
	}
}

func TestMusicUnderATurnKeepsNothingBack(t *testing.T) {
	sounding, _ := soundingReply(t)
	var o overReply
	*sounding = true
	for range openingFrames {
		o.filter(frameAt(echoLevel), false)
	}

	for i := range 3 * overReplyVoice {
		send, h := o.filter(frameAt(voiceLevel), false)
		if h != overNothing || len(send) != mic.FrameSamples || send[0] != voiceLevel {
			t.Fatalf("frame %d of a sentence said over music: settled %v, %d samples sent", i, h, len(send))
		}
	}

	// The reply begins while the user is speaking, and ends before that is settled.
	fed := 0
	for held := false; !held; fed++ {
		if fed > 3*overReplyVoice {
			t.Fatal("a voice over the reply that began never held it")
		}
		_, h := o.filter(frameAt(voiceLevel), true)
		held = h == overSound
	}
	send, h := o.filter(frameAt(voiceLevel), false)
	if h != overNoise || len(send) != (fed+1)*mic.FrameSamples {
		t.Fatalf("the reply ending under a voice: settled %v, %d samples sent, want %d frames", h, len(send), fed+1)
	}
}

func TestWhatWasSaidWhileTheSessionOpenedCatchesUp(t *testing.T) {
	soundingReply(t)
	var o overReply
	o.begin()

	waiting := 0
	say := func(frames, level int) {
		pcm := make([]int16, 0, frames*mic.FrameSamples)
		for range frames {
			pcm = append(pcm, frameAt(level)...)
		}
		send, _ := o.filter(pcm, false)
		waiting += len(send) / mic.FrameSamples
	}
	// The history before the wake word comes in pieces of many frames.
	say(50, 0)
	say(30, 0)
	if waiting != 0 {
		t.Fatalf("%d frames of the quiet before the wake word wait for the session, want none before a sound", waiting)
	}
	for range 60 {
		say(1, voiceLevel)
	}
	say(20, 0)
	for range 40 {
		say(1, voiceLevel)
	}
	if waiting != lateAfter+120 {
		t.Fatalf("%d frames wait for the session, want the sentence whole, its pause too, and %d before it", waiting, lateAfter)
	}

	o.sending()
	left := 0
	for range lateAfter + waiting + 20 {
		if send, _ := o.filter(frameAt(0), false); len(send) == 0 {
			left++
		}
	}
	if left != waiting {
		t.Fatalf("%d frames of quiet were left out to make up the %d that waited", left, waiting)
	}
}

func TestWhatIsSentCatchesUpWithTheMicrophones(t *testing.T) {
	o, _, _ := pastTheOpening(t)
	said := overReplyVoice + overReplyTail + overReplySure
	heard(o, said-1, voiceLevel)
	send, h := o.filter(frameAt(voiceLevel), true)
	behind := len(send)/mic.FrameSamples - 1
	if h != overUser || behind < said-1 {
		t.Fatalf("settled %v with the sentence %d frames behind, want the %d it was weighed for at least", h, behind, said-1)
	}

	left := 0
	for range lateAfter + behind + 20 {
		if send, _ := o.filter(frameAt(0), true); len(send) == 0 {
			left++
		}
	}
	if left != behind {
		t.Fatalf("%d frames of quiet were left out to make up %d", left, behind)
	}
}
