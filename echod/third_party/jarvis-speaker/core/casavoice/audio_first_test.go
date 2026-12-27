package casavoice

import (
	"context"
	"slices"
	"testing"
	"time"
)

type openingAudioSession struct {
	opened, closed chan struct{}
	packets        chan []int16
}

func (s *openingAudioSession) Opened() <-chan struct{}       { return s.opened }
func (s *openingAudioSession) Closed() <-chan struct{}       { return s.closed }
func (s *openingAudioSession) Events() <-chan map[string]any { return nil }
func (s *openingAudioSession) PCM() <-chan []int16           { return nil }
func (s *openingAudioSession) SendJSON(any) error            { panic("unexpected text turn") }
func (s *openingAudioSession) Token() string                 { return "" }
func (s *openingAudioSession) Close()                        { close(s.closed) }
func (s *openingAudioSession) SendPCM16(samples []int16) error {
	s.packets <- slices.Clone(samples)
	return nil
}

type bufferingRelay struct{ *openingAudioSession }

func (s bufferingRelay) BufferOpeningPCM(samples []int16) error { return s.SendPCM16(samples) }
func (s bufferingRelay) Stop(string)                            { s.Close() }

type earlyExitRelay struct {
	bufferingRelay
	ended  chan string
	reason chan string
}

func (s earlyExitRelay) OpeningEnded() <-chan string { return s.ended }
func (s earlyExitRelay) Stop(reason string)          { s.reason <- reason; s.Close() }

func TestOpeningEndsBeforeReady(t *testing.T) {
	for _, reason := range []string{"privacy", "other_device"} {
		s := earlyExitRelay{
			bufferingRelay: bufferingRelay{&openingAudioSession{make(chan struct{}), make(chan struct{}), make(chan []int16, 1)}},
			ended:          make(chan string, 1),
			reason:         make(chan string, 1),
		}
		e := NewEngine(func(EngineEvent) {})
		e.Start(nil, func(context.Context) (RealtimeSession, error) { return s, nil }, []int16{1}, false)
		select {
		case <-s.packets:
		case <-time.After(time.Second):
			t.Fatal("prefix not staged")
		}
		if reason == "privacy" {
			e.Stop(reason)
			select {
			case <-s.closed:
			default:
				t.Fatal("Stop returned with an open relay")
			}
		} else {
			s.ended <- reason
		}
		select {
		case got := <-s.reason:
			if got != reason || e.VoiceState() != "idle" {
				t.Fatalf("stop %q left state %s", got, e.VoiceState())
			}
		case <-time.After(time.Second):
			t.Fatalf("missed opening termination: %s", reason)
		}
	}
}

type stoppingRelay struct {
	bufferingRelay
	stop func()
}

func (s stoppingRelay) SendPCM16([]int16) error {
	s.stop()
	return nil
}

func TestStopDuringOpeningTailCannotReopenMicrophone(t *testing.T) {
	e := NewEngine(func(EngineEvent) {})
	s := stoppingRelay{
		bufferingRelay: bufferingRelay{&openingAudioSession{make(chan struct{}), make(chan struct{}), make(chan []int16)}},
		stop:           func() { e.Stop("privacy") },
	}
	e.Start(nil, func(context.Context) (RealtimeSession, error) { return s, nil }, []int16{1}, false)
	select {
	case <-s.packets:
	case <-time.After(time.Second):
		t.Fatal("prefix not staged")
	}
	if err := e.Audio([]int16{2}); err != nil {
		t.Fatal(err)
	}
	close(s.opened)
	select {
	case <-s.closed:
	case <-time.After(time.Second):
		t.Fatal("session survived privacy stop")
	}
	if got := e.VoiceState(); got != "idle" {
		t.Fatalf("stopped session became %s", got)
	}
}

func TestRelayStagesOnlyTheAcceptedPrefixUntilReady(t *testing.T) {
	for _, stop := range []bool{false, true} {
		s := bufferingRelay{&openingAudioSession{make(chan struct{}), make(chan struct{}), make(chan []int16, 3)}}
		e := NewEngine(func(EngineEvent) {})
		e.Start(nil, func(context.Context) (RealtimeSession, error) { return s, nil }, []int16{1, 2}, false)
		select {
		case prefix := <-s.packets:
			if !slices.Equal(prefix, []int16{1, 2}) {
				t.Fatalf("opening prefix: %v", prefix)
			}
		case <-time.After(time.Second):
			t.Fatal("relay waited for provider ready")
		}
		if err := e.Audio([]int16{3, 4}); err != nil {
			t.Fatal(err)
		}
		if stop {
			e.Stop("privacy")
		} else {
			close(s.opened)
			select {
			case tail := <-s.packets:
				if !slices.Equal(tail, []int16{3, 4}) {
					t.Fatalf("duplicate prefix or missing tail: %v", tail)
				}
			case <-time.After(time.Second):
				t.Fatal("missing tail after ready")
			}
			e.Stop("test")
		}
		select {
		case <-s.closed:
		case <-time.After(time.Second):
			t.Fatal("relay left open")
		}
		if len(s.packets) != 0 {
			t.Fatal("unexpected audio after stop")
		}
	}
}

func TestAudioFirstTurnPreservesHistoryAndOpeningAudio(t *testing.T) {
	s := &openingAudioSession{make(chan struct{}), make(chan struct{}), make(chan []int16, 3)}
	e := NewEngine(func(EngineEvent) {})
	e.Start(nil, func(context.Context) (RealtimeSession, error) { return s, nil }, []int16{1, 2}, false)
	defer e.Stop("test")
	if err := e.Audio([]int16{3, 4}); err != nil {
		t.Fatal(err)
	}
	close(s.opened)
	if err := e.Audio([]int16{5, 6}); err != nil {
		t.Fatal(err)
	}
	var got []int16
	deadline := time.After(3 * time.Second)
	for len(got) < 6 {
		select {
		case pcm := <-s.packets:
			got = append(got, pcm...)
		case <-deadline:
			t.Fatalf("timed out with samples %v", got)
		}
	}
	if !slices.Equal(got, []int16{1, 2, 3, 4, 5, 6}) {
		t.Fatalf("first-turn samples: %v", got)
	}
}
