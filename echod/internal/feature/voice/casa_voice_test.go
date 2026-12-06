package voice

import (
	"testing"

	cv "github.com/Fraank98/jarvis-speaker/core/casavoice"
)

func newCasaEventTest() (*casaVoiceBackend, *[]event) {
	events := []event{}
	b := &casaVoiceBackend{post: func(e event) { events = append(events, e) }}
	b.engine = cv.NewEngine(b.engineEvent)
	return b, &events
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
