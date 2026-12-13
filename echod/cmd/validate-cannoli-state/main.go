// validate-cannoli-state runs the daemon's config loader without starting the
// daemon. Build and execute it for linux/arm GOARM=7 with the candidate tags.
package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"

	"github.com/HuskerMinion/techo5/echod/internal/config"
)

func validate() error {
	if runtime.GOOS != "linux" || runtime.GOARCH != "arm" || strconv.IntSize != 32 {
		return errors.New("requires the target Linux ARM decoder")
	}
	dir, err := os.MkdirTemp("", "validate-state-")
	if err != nil {
		return errors.New("cannot allocate private decoder scratch")
	}
	defer os.RemoveAll(dir)
	const maxStateSize = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, maxStateSize+1))
	if err != nil || len(raw) > maxStateSize {
		return errors.New("cannot read state or state exceeds 16 MiB")
	}
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return errors.New("cannot stage state for the decoder")
	}
	store, err := config.Load(path)
	if err != nil {
		// Decoder errors can quote input, including a secret.
		return errors.New("target config decoder rejected state")
	}
	c := store.Get()
	if !c.Microphone.Muted {
		return errors.New("effective microphone mute is not true")
	}
	if c.CasaVoice.Live.Enabled {
		if _, ok := c.CasaVoice.RelaySettings(); !ok ||
			c.CasaVoice.Live.URL == "" || c.CasaVoice.Live.Token == "" || c.CasaVoice.Live.CertificateSHA256 == "" {
			return errors.New("effective Live relay settings are incomplete")
		}
	}
	effective, err := c.Fingerprint()
	if err != nil {
		return errors.New("cannot fingerprint effective state")
	}
	fmt.Printf("%x %s\n", sha256.Sum256(raw), effective)
	return nil
}

func main() {
	if err := validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}
