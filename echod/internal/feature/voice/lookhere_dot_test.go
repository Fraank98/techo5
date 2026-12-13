//go:build dot

package voice

import (
	"path/filepath"
	"testing"

	"github.com/HuskerMinion/techo5/echod/internal/config"
)

// The Dot has no screen to leave an answer on, so the phrases that open a page elsewhere are followed
// up like any other reply.
func TestPageAskedNeverSkipsListeningWithoutAScreen(t *testing.T) {
	config.Use(filepath.Join(t.TempDir(), "state.json"))
	for _, heard := range []string{"go home", "show the weather", "show the radar", "show the front door camera"} {
		if pageAsked(heard) {
			t.Errorf("%q is kept from a follow-up on a device without a screen", heard)
		}
	}
}
