package config

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadedEvidenceSurvivesBackingFileReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	base := []byte(`{"microphone":{"muted":true},"casa_voice":{}}`)
	changed := []byte(`{"microphone":{"muted":true},"casa_voice":{"live":{"enabled":true}}}`)
	write := func(raw []byte) {
		t.Helper()
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(base)
	store, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	write(changed)
	other, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	oldFingerprint, err := store.Get().Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	newFingerprint, err := other.Get().Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if store.sourceDigest != fmt.Sprintf("%x", sha256.Sum256(base)) || oldFingerprint == newFingerprint {
		t.Fatal("boot evidence did not distinguish original load from changed Live settings on disk")
	}
	write([]byte(`{"timers":{"local":[{"finish":42}]}}`))
	malformed, err := Load(path)
	if err == nil || malformed.sourceDigest != "" {
		t.Fatal("failed custom unmarshal must not carry a successful source fingerprint")
	}
}
