package voice

import "testing"

func TestCasaVoiceEventsPreserveTranscriptAndToolRounds(t *testing.T) {
	var events []event
	b := &casaVoiceBackend{generation: 1, post: func(e event) { events = append(events, e) }}
	b.event(1, map[string]any{"type": "conversation.item.input_audio_transcription.completed", "transcript": " che ore sono? "})
	b.event(1, map[string]any{"type": "response.output_audio_transcript.delta", "delta": "Sono "})
	b.event(1, map[string]any{"type": "response.output_audio_transcript.delta", "delta": "le cinque"})
	b.event(1, map[string]any{"type": "response.done", "response": map[string]any{"output": []any{map[string]any{"type": "function_call"}}}})
	if len(events) != 1 || events[0].kind != evHeard || events[0].text != "che ore sono?" {
		t.Fatalf("events %+v", events)
	}
	b.event(1, map[string]any{"type": "response.done", "response": map[string]any{"output": []any{}}})
	if len(events) != 3 {
		t.Fatalf("tool round ended the conversation: %+v", events)
	}
	if events[1].kind != evReplyText || events[1].text != "Sono le cinque" || events[2].kind != evRunEnd {
		t.Fatalf("events %+v", events)
	}
}

func TestCasaVoiceSpeechStartsInterruptAudio(t *testing.T) {
	var events []event
	b := &casaVoiceBackend{generation: 1, audioActive: true, post: func(e event) { events = append(events, e) }}
	b.event(1, map[string]any{"type": "input_audio_buffer.speech_started"})
	if len(events) != 1 || events[0].kind != evStreamEnd {
		t.Fatalf("events %+v", events)
	}
	if b.audioActive {
		t.Fatal("audio still active")
	}
}
