//go:build linux

package boot

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestLoadedConfigRecordIsPrivateAndIdentifiesThisProcess(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "loaded-config")
	source := strings.Repeat("a", 64)
	effective := strings.Repeat("b", 64)
	if err := publishLoadedConfig(dir, "", effective); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("an unsuccessful source load emitted evidence")
	}
	if err := publishLoadedConfig(dir, source, effective); err != nil {
		t.Fatal(err)
	}
	meta, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	proc, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	// This test's Linux process name has no spaces, so use the kernel's full
	// field number here rather than the production comm parser.
	start := strings.Fields(string(proc))[21]
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	expected := strings.Join([]string{strings.TrimSpace(string(boot)), strconv.Itoa(os.Getpid()), start, source, effective}, " ") + "\n"
	if meta.Mode().Perm() != 0o600 || string(actual) != expected {
		t.Fatal("private evidence does not bind both fingerprints to this process incarnation")
	}
}
