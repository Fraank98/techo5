package voice

import (
	"slices"
	"strings"
	"testing"

	cv "github.com/Fraank98/jarvis-speaker/core/casavoice"
	"github.com/HuskerMinion/techo5/echod/internal/config"
)

func newCasaEventTest() (*casaVoiceBackend, *[]event) {
	events := []event{}
	b := &casaVoiceBackend{post: func(e event) { events = append(events, e) }}
	b.engine = cv.NewEngine(b.engineEvent)
	return b, &events
}

func TestSameSlotWakeReleasesSpeechInTheResumedCasaTurn(t *testing.T) {
	c := idleTurn(t)
	cfg := config.Set()
	if err := cfg.CasaVoice().Set("https://127.0.0.1:1", "fixture", strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if err := cfg.CasaVoice().SetToken(strings.Repeat("x", 32)); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Wake(0).Realtime(true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.handle(event{kind: evCancel})
		streams.Wait()
		if err := cfg.CasaVoice().SetToken(""); err != nil {
			t.Error(err)
		}
	})
	b := c.casa
	c.be = b
	c.enter(phaseReplying)
	sounding, _ := soundingReply(t)
	*sounding = true
	heard(&b.over, openingFrames+overReplyKept, echoLevel)
	heard(&b.over, overReplyVoice+2, voiceLevel)
	c.handle(event{kind: evStart, slot: 0, woke: true})
	if !c.followUp || c.phase != phaseListening || c.be != b {
		t.Fatalf("same-slot wake failed to resume the Casa turn: phase %v, backend %T", c.phase, c.be)
	}
	next := frameAt(softLevel)
	send, decision := b.over.filter(next, true)
	if len(send) <= len(next) || !slices.Equal(send[len(send)-len(next):], next) || decision != overNothing {
		t.Fatalf("accepted wake lost the buffered onset or suffix: %d samples", len(send))
	}
}

func TestAcceptedInterruptionReleasesOnlyUnsentMicrophoneAudio(t *testing.T) {
	b, _ := newCasaEventTest()
	sounding, _ := soundingReply(t)
	*sounding = true
	heard(&b.over, openingFrames+overReplyKept, echoLevel)
	var want []int16
	var held []overHeard
	for i := range overReplyVoice + 2 {
		pcm := frameAt(voiceLevel)
		pcm[0] += int16(i)
		want = append(want, pcm...)
		send, decision := b.over.filter(pcm, true)
		if decision != overNothing {
			held = append(held, decision)
		}
		for _, sample := range send {
			if sample != 0 {
				t.Fatal("sent unconfirmed speech")
			}
		}
	}
	if !settledAs(held, overSound) {
		t.Fatal("fixture did not leave speech awaiting confirmation")
	}
	// Provider speech confirmation and a same-slot local wake both interrupt an
	// existing reply. Its playback state can lag that decision by several seconds.
	b.engineEvent(cv.EngineEvent{Kind: cv.EventState, State: "user_speaking"})
	for i, reference := range []bool{true, false, true} {
		*sounding = reference
		next := frameAt(softLevel)
		send, heard := b.over.filter(next, true)
		if i == 0 {
			for len(send) > 0 && send[0] == echoLevel {
				send = send[1:]
			}
		}
		if !slices.Equal(send, append(want, next...)) || heard != overNothing {
			t.Fatalf("follow-up: got %d samples, want %d without a second interruption", len(send), len(want)+len(next))
		}
		want = nil
	}
	b.engineEvent(cv.EngineEvent{Kind: cv.EventPlayback, Action: "started", ResponseID: "next"})
	if _, loud := heard(&b.over, openingFrames, noiseLevel); loud != 0 {
		t.Fatal("the following reply lost its echo protection")
	}
}

func TestDrainedPlaybackDoesNotReopenAReplyOnLatePCM(t *testing.T) {
	b, events := newCasaEventTest()
	play := func(action, id string) {
		b.engineEvent(cv.EngineEvent{Kind: cv.EventPlayback, Action: action, ResponseID: id})
	}
	pcm := func(mark byte) { b.engineEvent(cv.EngineEvent{Kind: cv.EventAudio, Audio: []byte{mark, 0}}) }
	play("started", "old")
	pcm(1)
	play("stopped", "old")
	pcm(2)
	play("started", "new")
	pcm(3)
	var delivered []byte
	for _, e := range *events {
		if e.kind == evStreamAudio {
			delivered = append(delivered, e.audio[0])
		}
	}
	if !slices.Equal(delivered, []byte{1, 3}) {
		t.Fatalf("audio delivered across replies: %v, want [1 3]", delivered)
	}
}

func TestCasaVoiceAdapterPreservesTranscriptEvents(t *testing.T) {
	b, events := newCasaEventTest()
	b.engineEvent(cv.EngineEvent{Kind: cv.EventHeard, Text: "che ore sono?"})
	b.engineEvent(cv.EngineEvent{Kind: cv.EventReplyText, Text: "Sono le cinque", Spoken: true})
	if len(*events) != 2 {
		t.Fatalf("events %+v", *events)
	}
	if (*events)[0].kind != evHeard || (*events)[0].text != "che ore sono?" {
		t.Fatalf("heard event %+v", (*events)[0])
	}
	if (*events)[1].kind != evReplyText || (*events)[1].text != "Sono le cinque" || !(*events)[1].spoken {
		t.Fatalf("reply event %+v", (*events)[1])
	}
	for _, e := range *events {
		if e.kind == evRunEnd {
			t.Fatal("a response must not close the follow-up session")
		}
	}
}

func TestCasaVoiceAdapterEndsInterruptedAudio(t *testing.T) {
	b, events := newCasaEventTest()
	b.engineEvent(cv.EngineEvent{Kind: cv.EventStreamEnd})
	if len(*events) != 1 || (*events)[0].kind != evStreamEnd {
		t.Fatalf("events %+v", *events)
	}
}
