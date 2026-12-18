package detect

import (
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestClipRequiresPrivateReaderAndFullConsentWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wake")
	pcm := make([]int16, 32000)
	if armedClip(path, time.Now(), pcm) != nil {
		t.Fatal("enabled without a pipe")
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if armedClip(path, time.Now().Add(time.Minute), pcm) != nil {
		t.Fatal("ordinary file could record audio")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, delay := range []time.Duration{time.Second, 121 * time.Second} {
		if armedClip(path, info.ModTime().Add(delay), pcm) != nil {
			t.Fatalf("capture allowed outside consent window: %v", delay)
		}
	}
	clip := armedClip(path, info.ModTime().Add(3*time.Second), pcm)
	if clip == nil {
		t.Fatal("valid pipe not recognized")
	}
	if err := clip.write(); err == nil {
		t.Fatal("write succeeded without a reader")
	}
}

func TestClipIsPrivateSingleUseAndCleared(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wake")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	info, err := reader.Stat()
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]int16, 32000)
	pcm[0], pcm[31999] = 123, 456
	clip := armedClip(path, info.ModTime().Add(3*time.Second), pcm)
	if clip == nil {
		t.Fatal("not armed")
	}
	done := make(chan error, 1)
	go func() { done <- clip.write() }()
	data := make([]byte, 64000)
	if err := reader.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(reader, data); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint16(data) != 123 || binary.LittleEndian.Uint16(data[63998:]) != 456 {
		t.Fatal("wrong PCM boundaries")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) || pcm[0] != 0 || pcm[31999] != 0 {
		t.Fatal("capture was retained or could be repeated")
	}
}
