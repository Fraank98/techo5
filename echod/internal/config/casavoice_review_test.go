package config

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestLiveImportBindsCredentialToCompleteRelayIdentity(t *testing.T) {
	device := Defaults()
	device.CasaVoice = CasaVoice{URL: "https://main.example", DeviceID: "device", Token: "main-local",
		CertificateSHA256: "main-pin", Live: CasaVoiceLive{Enabled: true, URL: "https://relay.example",
			CertificateSHA256: "relay-pin-a", Token: "live-local"}}
	for _, tt := range []struct {
		name    string
		change  func(*CasaVoice)
		want    string
		reenter bool
	}{
		{"same", func(*CasaVoice) {}, "live-local", false},
		{"main pin only", func(c *CasaVoice) { c.CertificateSHA256 = "new-main-pin" }, "live-local", false},
		{"pin", func(c *CasaVoice) { c.Live.CertificateSHA256 = "relay-pin-b" }, "", true},
		{"url", func(c *CasaVoice) { c.Live.URL = "https://other.example" }, "", true},
		{"device", func(c *CasaVoice) { c.DeviceID = "another" }, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			incoming := device
			tt.change(&incoming.CasaVoice)
			incoming.CasaVoice.Live.Token = "file-token"
			file, err := Export(incoming, "test", "v0")
			if err != nil {
				t.Fatal(err)
			}
			result, err := Restored(device, file, "test")
			if err != nil {
				t.Fatal(err)
			}
			if got := result.Config.CasaVoice.Live.Token; got != tt.want {
				t.Fatalf("live token = %q", got)
			}
			if got := slices.Contains(result.Reenter, "Casa Voice Live's device token"); got != tt.reenter {
				t.Fatalf("reenter = %v", result.Reenter)
			}
			if (tt.name == "pin" || tt.name == "main pin only") && result.Config.CasaVoice.Token != "main-local" {
				t.Fatal("legacy main credential changed")
			}
		})
	}
}

func TestLiveSettingsExportOmitsZeroAndRoundTripsNonDefault(t *testing.T) {
	cfg := Defaults()
	file, err := Export(cfg, "test", "v0")
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(file, &envelope); err != nil {
		t.Fatal(err)
	}
	var casa map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Settings["casa_voice"], &casa); err != nil {
		t.Fatal(err)
	}
	if _, ok := casa["live"]; ok {
		t.Fatal("zero live block exported")
	}
	cfg.CasaVoice.Live = CasaVoiceLive{Enabled: true, Gate: "raw", URL: "https://relay.example", CertificateSHA256: "pin"}
	file, err = Export(cfg, "test", "v0")
	if err != nil {
		t.Fatal(err)
	}
	restored, err := Restored(Defaults(), file, "test")
	if err != nil {
		t.Fatal(err)
	}
	if got := restored.Config.CasaVoice.Live; got != cfg.CasaVoice.Live {
		t.Fatalf("live settings = %+v", got)
	}
}
