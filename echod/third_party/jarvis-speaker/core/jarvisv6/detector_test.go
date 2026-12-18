package jarvisv6

import (
	"os"
	"slices"
	"testing"
)

func TestFrontendMatchesAndroidTaps(t *testing.T) {
	if err := checkFrontend(); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryIsCausalAndBounded(t *testing.T) {
	h := newPCMHistory()
	for block := 0; block < 30; block++ {
		pcm := make([]int16, 1280)
		for i := range pcm {
			pcm[i] = int16(block)
		}
		h.append(pcm)
	}
	end := h.samples - 640
	window, err := h.read(end)
	if err != nil {
		t.Fatal(err)
	}
	if len(window) != historySamples || window[len(window)-1] != 29 {
		t.Fatal("latest sample missing")
	}
	if _, err := h.read(h.samples + 1); err == nil {
		t.Fatal("future audio accepted")
	}
	if _, err := h.read(end - historyBlock - 1); err == nil {
		t.Fatal("stale audio accepted")
	}
}

func TestV6ModelSelfChecks(t *testing.T) {
	dir := os.Getenv("JARVIS_V6_MODEL_DIR")
	if dir == "" {
		t.Skip("private V6 models not supplied")
	}
	detector, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	// With the original six-window model as the reference, check every
	// feature in time order, not just the two final classification scores.
	serial, err := loadNetwork(dir, "embedding_model.tflite", []int{6, 76, 32, 1}, 6*96)
	if err != nil {
		t.Fatal(err)
	}
	spectrum := make([]float32, 200*32)
	for i := range spectrum {
		spectrum[i] = float32((i*17)%97) * .025
	}
	var windows []float32
	for end := 200; end >= 160; end -= 8 {
		windows = append(windows, spectrum[(end-76)*32:end*32]...)
	}
	want, err := serial.run(windows)
	if err != nil {
		t.Fatal(err)
	}
	got, err := detector.proof.embed(spectrum)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatal("overlapping extraction changed the conversation features")
	}
	// A loud prefix can raise the noise floor even for a silent suffix.
	full, err := loadNetwork(dir, "melspectrogram.tflite", []int{1, 32480}, 200*32)
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]float32, 32480)
	for i := 480; i < len(pcm); i++ {
		pcm[i] = float32((i*113)%4001 - 2000)
	}
	for _, end := range []int{len(pcm), 6200, 480} {
		clear(pcm[end:])
		all, err := full.run(pcm)
		if err != nil {
			t.Fatal(err)
		}
		tail, err := detector.proof.melTail(pcm)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(tail, all[(200-embeddingRows)*32:]) {
			t.Fatalf("split mel changed the embedding window, signal ends at %d", end)
		}
	}
	// Run several synthetic frames through the complete streaming pipeline.
	for i := 0; i < 100; i++ {
		frame := make([]int16, 320)
		if _, _, _, err := detector.Process(frame); err != nil {
			t.Fatal(err)
		}
	}
}
