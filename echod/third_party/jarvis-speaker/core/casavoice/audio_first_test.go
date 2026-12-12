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
