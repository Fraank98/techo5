package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
)

// Fingerprint identifies the typed settings, including defaults and migrations.
// Device is excluded by Config's JSON contract: it is supplied at process start.
func (c Config) Fingerprint() (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("marshal loaded settings: %w", err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}
