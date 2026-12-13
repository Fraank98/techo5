package casavoice

import (
	"context"
	"encoding/binary"
	"os"
	"testing"
	"time"
)

func TestProviderTranscription(t *testing.T) {
	endpoint := os.Getenv("CASA_VOICE_URL")
	token := os.Getenv("CASA_VOICE_TOKEN")
	pin := os.Getenv("CASA_VOICE_PIN")
	wav := os.Getenv("CASA_VOICE_WAV")
	if endpoint == "" || token == "" || pin == "" || wav == "" {
		t.Skip("explicit provider test inputs not supplied")
	}
	client, err := NewClient(Config{URL: endpoint, DeviceID: "cannoli", Token: token, CertificateSHA256: pin})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(wav)
	if err != nil {
		t.Fatal(err)
	}
	samples := wavSamples(t, raw)
	pcm := make([]byte, 2*len(samples))
	for i, sample := range samples {
		binary.LittleEndian.PutUint16(pcm[2*i:], uint16(sample))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := client.Presence(ctx, true); err != nil {
		t.Fatal(err)
	}
	result, err := client.Transcribe(ctx, pcm)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Mimir transcript: %s", result.Text)
	if result.Text == "" {
		t.Fatal("empty Mimir transcript")
	}
}

// TestProviderSpeech is an explicit paid/integration test, skipped unless all
// runtime inputs and a local WAV are supplied. It never embeds credentials.
func TestProviderSpeech(t *testing.T) {
	endpoint := os.Getenv("CASA_VOICE_URL")
	token := os.Getenv("CASA_VOICE_TOKEN")
	pin := os.Getenv("CASA_VOICE_PIN")
	wav := os.Getenv("CASA_VOICE_WAV")
	if endpoint == "" || token == "" || pin == "" || wav == "" {
		t.Skip("explicit provider test inputs not supplied")
	}
	client, err := NewClient(Config{URL: endpoint, DeviceID: "cannoli", Token: token, CertificateSHA256: pin})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	session, err := DialWebRTC(ctx, client, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { session.Close(); _ = client.Stop(context.Background(), session.Token(), "user") }()
	select {
	case <-session.Opened():
	case <-ctx.Done():
		t.Fatal("data channel timeout")
	}
	raw, err := os.ReadFile(wav)
	if err != nil {
		t.Fatal(err)
	}
	pcm := wavSamples(t, raw)
	for len(pcm) > 0 {
		n := min(320, len(pcm))
		if err := session.SendPCM16(pcm[:n]); err != nil {
			t.Fatal(err)
		}
		pcm = pcm[n:]
	}
	// Realtime needs trailing silence to close the VAD utterance.
	for i := 0; i < 100; i++ {
		if err := session.SendPCM16(make([]int16, 320)); err != nil {
			t.Fatal(err)
		}
	}
	heard := false
	go func() {
		for range session.PCM() {
		}
	}()
	for {
		select {
		case event := <-session.Events():
			kind, _ := event["type"].(string)
			t.Logf("provider event: %s", kind)
			if kind == "conversation.item.input_audio_transcription.completed" {
				heard = true
				t.Logf("provider transcript: %v", event["transcript"])
			}
			if kind == "response.done" {
				if heard {
					return
				}
				t.Fatal("provider completed without a transcript")
			}
			if kind == "error" {
				t.Fatalf("provider error: %v", event)
			}
		case <-ctx.Done():
			t.Fatal("provider test timeout")
		}
	}
}

func wavSamples(t *testing.T, data []byte) []int16 {
	t.Helper()
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		t.Fatal("not WAV")
	}
	for at := 12; at+8 <= len(data); {
		size := int(binary.LittleEndian.Uint32(data[at+4:]))
		start := at + 8
		if size < 0 || start+size > len(data) {
			t.Fatal("bad WAV chunk")
		}
		if string(data[at:at+4]) == "data" {
			out := make([]int16, size/2)
			for i := range out {
				out[i] = int16(binary.LittleEndian.Uint16(data[start+2*i:]))
			}
			return out
		}
		at = start + size + (size & 1)
	}
	t.Fatal("WAV data missing")
	return nil
}
