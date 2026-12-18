package voice

import (
	"log/slog"
	"math"
	"math/bits"
	"sync"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/mic"
	"github.com/HuskerMinion/techo5/echod/internal/lib/vad"
)

const (
	// Protect the uplink at playback onset and briefly after rejecting a candidate.
	// Neither interval changes the sound coming out of the speaker.
	replyOpening = 2500 * time.Millisecond
	replyResumed = time.Second

	// overReplyLevel is how loud a frame of what is sent has to be to count toward a sound over the
	// reply, and overReplyFrames how many of the last overReplyWindow have to be for one to have begun:
	// a tenth of a second.
	overReplyLevel  = 500.0
	overReplyFrames = 5
	overReplyWindow = 8

	// overReplyKept is how many frames what is sent runs behind the microphones while a reply sounds,
	// 0.3 s: where a sound that begins is heard from, by the voice detector and by the provider.
	overReplyKept = 16

	// voiceLikely and voiceSure are what the voice detector has to make of a window for it to count as
	// a voice, and as one beyond doubt.
	voiceLikely = 0.5
	voiceSure   = 0.8

	// A likely voice enters confirmation after 0.2 s; playback continues.
	overReplyVoice = 10

	// After the initial transient, require continued speech rather than treating a short burst as a turn.
	overReplyTail   = 15
	overReplySure   = 10
	overReplyLikely = 20
	overReplyWait   = 50
	overReplySilent = 25

	// overReplyQuiet is how many frames in a row without a loud one end a sound, 0.6 s, which is over
	// the pause after a name; overReplyLongest how many one is weighed for with the reply playing, 3 s.
	overReplyQuiet   = 30
	overReplyLongest = 150

	// lateLevel is how quiet a frame has to be to be left out while what is sent runs late, and
	// lateAfter how many in a row come first, so the gaps between words keep their length.
	lateLevel = 50.0
	lateAfter = 10

	// attenuateGain is what gateAttenuate multiplies every sample by once the opening is past: -12 dB.
	attenuateGain = 0.25
)

// gateMode is what is sent of the microphones while the reply sounds. The zero value is the filter's
// own confirmation of a voice over the reply; the others send it all or part of it as it is, and leave
// what to do about speech over the reply to the remote model.
type gateMode int

const (
	gateConfirm    gateMode = iota // gate: the local weighing below
	gateRaw                        // raw: the microphones untouched, always
	gateOpening                    // opening: silence for the opening of the reply, then untouched
	gateAttenuate                  // attenuate: as opening, then 12 dB down for as long as the reply sounds
	gateHalfDuplex                 // halfduplex: silence for as long as the reply sounds
)

// parseGateMode is the mode a name stands for, exactly as written in lower case.
func parseGateMode(s string) (gateMode, bool) {
	switch s {
	case "gate":
		return gateConfirm, true
	case "raw":
		return gateRaw, true
	case "opening":
		return gateOpening, true
	case "attenuate":
		return gateAttenuate, true
	case "halfduplex":
		return gateHalfDuplex, true
	}
	return gateConfirm, false
}

// replySounding is whether the reply is coming out of the speaker, which starts well after the turn is
// replying: the player brings the amplifier up first, and the provider's audio takes its time.
var replySounding = func() bool { return mic.Get().Canceling() }

// voiceDetector is how likely each window of a sound is to be a voice (vad.Detector).
type voiceDetector interface {
	Reset()
	Step(pcm []int16) float32
}

var newVoiceDetector = func() voiceDetector { return vad.New() }

// Each audio stream keeps its own recurrent state and partial 32 ms window.
type voiceWindows struct {
	ears    voiceDetector
	unheard []int16
	likely  float32
}

// overHeard is what a frame of microphone audio settles about a sound over the reply.
type overHeard int

const (
	overNothing overHeard = iota
	overSound             // possible speech, diagnostic only
	overNoise             // possible speech dismissed, diagnostic only
	overUser              // it is the user speaking: the reply stops
)

// overReply is the device's share of Casa Voice while its own reply sounds: it keeps the opening of the
// reply from the provider, and after it tells the user speaking over the rest from a noise in the room.
//
// Measured on an Echo Dot 5th gen with the factory chain as tools/factory-aec tunes it, on six
// recorded conversations (2026-12-09 and -10). The chain lets pieces of a reply through as it starts, at
// the level of a voice, up to 2 s in; the provider's voice detector takes them for the user and cuts the
// reply it has just begun. So the opening is not sent: silence goes instead, which keeps the stream's
// pacing.
//
// Past the opening the reply alone stays under -50 dBFS, through one of 19 s, and a voice over it comes
// through at -20. So does a cough, a phone put down beside the device, and now and then 0.2 to 0.5 s of
// the reply itself; and of a voice only pieces come through while the reply goes on, being 5 to 12 dB
// under it at the microphones. Loudness and length do not tell these apart: every rule made of them
// either stopped the reply for the phone or took one sentence in three for a noise.
//
// Possible speech is buffered on the microphone side while playback continues at its normal level.
// Only confirmed speech interrupts; its buffered onset goes to the provider with it.
type overReply struct {
	mu       sync.Mutex
	sounding bool
	opening  int  // samples still to keep back, of the opening or after a hold
	recent   uint // one bit a frame, the latest lowest, set for a loud one
	began    bool // a sound has begun and is not settled yet
	held     bool // holding microphone samples for confirmation, not holding playback
	age      int  // frames since it began, or since the reply was held
	still    int  // frames since the last loud one
	voice    int  // frames of likely voice, in the sound or since the reply's tail passed
	sure     int  // frames of sure voice since the reply's tail passed
	last     int  // age at the last frame of likely voice with the reply held
	user     bool // the user was heard over this reply, which is said once
	voiceWindows
	// kept is what has not been sent yet: the frames what is sent runs behind by, and all of a sound
	// that is being weighed.
	kept []int16
	// Once the reply has been explicitly interrupted, don't weigh the same utterance
	// again while the playback reference drains. Flush only audio the gate still owns.
	interrupted bool
	release     []int16
	// late is how many samples behind the microphones the provider is, from kept audio having gone to it
	// in one piece or from what was said while the session was opening, and calm the quiet frames in a
	// row sent since.
	late, calm int
	// unsent is the session still opening: what is sent waits for it, and none of it has gone out.
	// waited is how many samples do, and energy the sum of their squares, for the log when it opens.
	unsent bool
	waited int
	energy float64
	// The Live relay plays the opening out at capture speed. Track the
	// end of speech in that queue, excluding any trailing silence.
	openingVoice voiceWindows
	voiceEnd     int
	// lead is the quiet that waits so far with no sound after it yet, the last lateAfter frames of it:
	// what goes ahead of the first sound. spoken is that sound having come.
	lead   []int16
	spoken bool
	// mode is what is sent while the reply sounds.
	mode gateMode
}

func (o *overReply) setMode(m gateMode) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.mode = m
}

// begin is a session being opened: the last one is forgotten, and nothing goes out until sending.
func (o *overReply) begin() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sounding, o.began, o.held, o.user, o.kept, o.late, o.calm = false, false, false, false, nil, 0, 0
	o.interrupted, o.release = false, nil
	o.unsent, o.waited, o.energy, o.lead, o.spoken = true, 0, 0, nil, false
	o.openingVoice, o.voiceEnd = voiceWindows{}, 0
	if config.Get().CasaVoice.Live.Enabled {
		o.openingVoice.ears = newVoiceDetector()
	}
}

func (o *overReply) interrupt() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.release = append(o.release, o.kept...)
	o.kept = nil
	o.interrupted, o.sounding, o.began, o.held = true, false, false, false
}

// On connection only the voiced part of the opening needs to reach the
// provider. Subsequent speech follows whatever audio is still ahead of it.
func (o *overReply) speechDelay(opening bool) time.Duration {
	o.mu.Lock()
	defer o.mu.Unlock()
	if opening {
		return durationOf(o.voiceEnd)
	}
	return durationOf(o.late)
}

func (o *overReply) playbackStarted() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.interrupted = false
}

// sending is the session open, and what waited for it going out a frame at a time.
func (o *overReply) sending() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.unsent {
		return
	}
	o.unsent = false
	o.openingVoice = voiceWindows{}
	level := math.Sqrt(o.energy / float64(max(o.waited, 1)))
	slog.Info("casa voice: what waited for the session goes out", "ms", o.waited*1000/mic.Rate,
		"voice_end_ms", o.voiceEnd*1000/mic.Rate,
		"rmsdbfs", math.Round(20*math.Log10(max(level, 1)/32768)*10)/10)
}

// filter is what to send for one frame of microphone audio, which can be nothing or more than the
// frame, and what the frame settled. replying is whether the provider is speaking: the speaker also
// sounds with music ducked under a turn, and what the user says then is theirs to say.
func (o *overReply) filter(pcm []int16, replying bool) (send []int16, heard overHeard) {
	sounding := replySounding()

	o.mu.Lock()
	defer o.mu.Unlock()

	if o.interrupted {
		send = pcm
	} else {
		send, heard = o.weigh(pcm, sounding, replying)
	}
	if len(o.release) > 0 {
		send, o.release = append(o.release, send...), nil
	}

	// What was kept and then sent in one piece reaches the provider a frame at a time, and so does all
	// that was said while the session was opening, the history before the wake word included: some
	// 4.6 s of it, 2.25 s of history and 2.4 s to connect (measured 2026-12-10). Everything after would
	// run that much late for the rest of the conversation. Quiet is left out until it does not.
	//
	// Not out of what waits for the session, though: that is the first sentence, all of it when it ended
	// before the session opened (2026-12-11), and it goes as it was said. What it runs late by is made
	// up from the quiet after it. Only the quiet before its first sound is left out: the history reaches
	// back 3 s for a wake word that can be 2.5 s late or 0.6 (detect's v6Heard), and 2.4 s of nothing
	// ahead of the sentence put the reply that much later (2026-12-12).
	switch {
	case o.unsent:
		send = o.fromFirstSound(send)
		if o.openingVoice.ears != nil {
			for at := 0; at < len(send); at += mic.FrameSamples {
				end := min(at+mic.FrameSamples, len(send))
				if o.openingVoice.hear(send[at:end]) >= voiceLikely {
					o.voiceEnd = o.waited + end
				}
			}
		}
		o.late += len(send)
		o.waited += len(send)
		for _, s := range send {
			o.energy += float64(s) * float64(s)
		}
		return send, heard
	case o.late > 0 && len(send) == len(pcm):
		send = o.withoutQuiet(send)
	default:
		o.calm = 0
	}
	o.late = max(o.late+len(send)-len(pcm), 0)
	return send, heard
}

// A single click in the history can make fromFirstSound queue seconds of
// quiet before the wake. Keep the click itself and both margins. Only
// compact a gap that is quiet sample by sample, never a pause after speech.
func compactOpening(pcm []int16) []int16 {
	const frame = mic.FrameSamples
	first := -1
	for at := 0; at+frame <= len(pcm); at += frame {
		block := pcm[at : at+frame]
		if rms(block) < lateLevel {
			continue
		}
		if first < 0 {
			// A burst spanning more than 2 ms can be the onset of a word.
			lo, hi := frame, -1
			for i, x := range block {
				if x < -lateLevel || x > lateLevel {
					lo, hi = min(lo, i), i
				}
			}
			if hi < lo || hi-lo+1 > mic.Rate*2/1000 {
				return pcm
			}
			first = at
			continue
		}
		start := first + (1+lateAfter)*frame
		end := at - 2*lateAfter*frame
		if end <= start {
			return pcm
		}
		for _, x := range pcm[start:end] {
			if x < -lateLevel/2 || x > lateLevel/2 {
				return pcm
			}
		}
		out := make([]int16, 0, len(pcm)-(end-start))
		out = append(out, pcm[:start]...)
		return append(out, pcm[end:]...)
	}
	return pcm
}

// fromFirstSound is pcm from the first sound that waits for the session, with the lateAfter frames of
// quiet before it: nothing until that sound comes, all of pcm once it has.
func (o *overReply) fromFirstSound(pcm []int16) []int16 {
	for at := 0; !o.spoken && at < len(pcm); at += mic.FrameSamples {
		frame := pcm[at:min(at+mic.FrameSamples, len(pcm))]
		if rms(frame) >= lateLevel {
			o.spoken = true
			pcm, o.lead = append(o.lead, pcm[at:]...), nil
			break
		}
		o.lead = append(o.lead, frame...)
		o.lead = o.lead[max(len(o.lead)-lateAfter*mic.FrameSamples, 0):]
	}
	if !o.spoken {
		return nil
	}
	return pcm
}

// withoutQuiet is pcm less its quiet frames, but for the first lateAfter of each run of them.
func (o *overReply) withoutQuiet(pcm []int16) []int16 {
	var loud []int16
	for len(pcm) > 0 {
		frame := pcm[:min(mic.FrameSamples, len(pcm))]
		pcm = pcm[len(frame):]
		if rms(frame) >= lateLevel {
			o.calm = 0
		} else if o.calm++; o.calm > lateAfter {
			continue
		}
		loud = append(loud, frame...)
	}
	return loud
}

func (o *overReply) weigh(pcm []int16, sounding, replying bool) ([]int16, overHeard) {
	if o.mode != gateConfirm {
		return o.gate(pcm, sounding), overNothing
	}
	// A dip in the playback reference must not release an unconfirmed candidate.
	if !sounding && !o.held {
		send := append(o.kept, pcm...)
		o.sounding, o.began, o.kept = false, false, nil
		return send, overNothing
	}
	if !o.sounding {
		o.sounding, o.opening, o.recent, o.began, o.held, o.user = true, samplesIn(replyOpening), 0, false, false, false
	}
	if o.opening > 0 {
		o.opening -= len(pcm)
		return make([]int16, len(pcm)), overNothing
	}
	if o.user || !replying {
		heard := overNothing
		if o.held {
			heard = overNoise
		}
		send := append(o.kept, pcm...)
		o.began, o.held, o.recent, o.kept = false, false, 0, nil
		return send, heard
	}

	loud := rms(pcm) >= overReplyLevel
	o.kept = append(o.kept, pcm...)
	if !o.began {
		o.recent <<= 1
		if loud {
			o.recent |= 1
		}
		if bits.OnesCount(o.recent&(1<<overReplyWindow-1)) >= overReplyFrames {
			o.begins(len(pcm))
			return nil, overNothing
		}
		passed := max(len(o.kept)-overReplyKept*len(pcm), 0)
		o.kept = o.kept[passed:]
		// Keep the uplink paced without letting the provider interrupt on a
		// knock that the local detector never accepted. Keep the onset in kept.
		return make([]int16, passed), overNothing
	}

	o.age++
	likely := o.hear(pcm)
	if !o.held {
		if loud {
			o.still = 0
		} else {
			o.still++
		}
		if likely >= voiceLikely {
			o.voice++
		}
		switch {
		case o.voice >= overReplyVoice:
			o.held, o.age, o.voice, o.sure, o.last = true, 0, 0, 0, 0
			return nil, overSound
		case o.still >= overReplyQuiet || o.age >= overReplyLongest:
			o.began, o.recent, o.kept = false, 0, nil
		}
		return nil, overNothing
	}

	if o.age <= overReplyTail {
		return nil, overNothing
	}
	if likely >= voiceSure {
		o.sure++
	}
	if likely >= voiceLikely {
		o.voice++
		o.last = o.age
	}
	switch {
	case o.sure >= overReplySure || o.voice >= overReplyLikely:
		send := o.kept
		o.began, o.held, o.user, o.kept = false, false, true, nil
		return send, overUser
	case o.age >= overReplyTail+overReplyWait || o.age-max(o.last, overReplyTail) >= overReplySilent:
		o.began, o.held, o.recent, o.kept, o.opening = false, false, 0, nil, samplesIn(replyResumed)
		return nil, overNoise
	}
	return nil, overNothing
}

// gate is what to send for a frame in the modes that do not weigh a voice over the reply.
func (o *overReply) gate(pcm []int16, sounding bool) []int16 {
	if o.mode == gateRaw {
		return pcm
	}
	if !sounding {
		o.sounding = false
		return pcm
	}
	if !o.sounding {
		o.sounding, o.opening = true, samplesIn(replyOpening)
	}
	if o.mode == gateHalfDuplex {
		return make([]int16, len(pcm))
	}
	if o.opening > 0 {
		o.opening -= len(pcm)
		return make([]int16, len(pcm))
	}
	if o.mode != gateAttenuate {
		return pcm
	}
	quieter := make([]int16, len(pcm))
	for i, s := range pcm {
		quieter[i] = int16(float64(s) * attenuateGain)
	}
	return quieter
}

// begins is a sound over the reply beginning: the voice detector hears it from what was kept, afresh,
// since what it heard before makes it slow to believe a voice (vad.Detector.Reset).
func (o *overReply) begins(frame int) {
	o.began, o.age, o.still, o.voice = true, 0, 0, 0
	if o.ears == nil {
		o.ears = newVoiceDetector()
	}
	o.ears.Reset()
	o.unheard, o.likely = o.unheard[:0], 0
	frames := len(o.kept) / frame
	for i := range frames {
		likely := o.hear(o.kept[i*frame : (i+1)*frame])
		if i >= frames-overReplyFrames-1 && likely >= voiceLikely {
			o.voice++
		}
	}
}

// hear gives the voice detector one more frame and returns what it made of the last whole window.
func (o *voiceWindows) hear(pcm []int16) float32 {
	o.unheard = append(o.unheard, pcm...)
	for len(o.unheard) >= vad.Window {
		o.likely = o.ears.Step(o.unheard[:vad.Window])
		o.unheard = o.unheard[:copy(o.unheard, o.unheard[vad.Window:])]
	}
	return o.likely
}

func rms(pcm []int16) float64 {
	if len(pcm) == 0 {
		return 0
	}
	var sum float64
	for _, s := range pcm {
		sum += float64(s) * float64(s)
	}
	return math.Sqrt(sum / float64(len(pcm)))
}
