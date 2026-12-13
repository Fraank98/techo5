package config

import (
	"strings"
	"testing"
)

func TestLiveTokenDoesNotTravelAndStaysWithItsDevice(t *testing.T) {
	source := Defaults()
	source.CasaVoice = CasaVoice{URL: "https://main.example", DeviceID: "device", Token: "source-main-token",
		CertificateSHA256: "main-pin", Live: CasaVoiceLive{Enabled: true, URL: "https://relay.example",
			Token: "source-live-token", CertificateSHA256: "relay-pin"}}
	file, err := Export(source, "test", "v0")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(file), "source-live-token") || !strings.Contains(string(file), "https://relay.example") || !strings.Contains(string(file), "relay-pin") {
		t.Fatal("live secret escaped or settings were lost")
	}
	here := source
	here.CasaVoice.Live.Token = "device-live-token"
	restored, err := Restored(here, file, "test")
	if err != nil {
		t.Fatal(err)
	}
	if restored.Config.CasaVoice.Live.Token != "device-live-token" {
		t.Fatal("device's relay token was not retained")
	}
	here.CasaVoice.Live.URL = "https://different.example"
	restored, err = Restored(here, file, "test")
	if err != nil {
		t.Fatal(err)
	}
	if restored.Config.CasaVoice.Live.Token != "" {
		t.Fatal("relay token carried to another endpoint")
	}
}

func TestCasaVoiceRelaySettings(t *testing.T) {
	base := CasaVoice{URL: "https://main.example", DeviceID: "device", Token: strings.Repeat("a", 32), CertificateSHA256: strings.Repeat("a", 64)}
	valid := CasaVoiceLive{URL: "https://relay.example", Token: strings.Repeat("b", 32), CertificateSHA256: strings.Repeat("b", 64)}
	tests := []struct {
		name string
		live CasaVoiceLive
		ok   bool
		want CasaVoice
	}{
		{"parent", CasaVoiceLive{}, true, base},
		{"overrides", valid, true, CasaVoice{URL: valid.URL, DeviceID: "device", Token: valid.Token, CertificateSHA256: valid.CertificateSHA256}},
		{"partial", CasaVoiceLive{URL: valid.URL}, false, CasaVoice{}},
		{"invalid URL", CasaVoiceLive{URL: "http://relay.example", Token: valid.Token, CertificateSHA256: valid.CertificateSHA256}, false, CasaVoice{}},
		{"invalid pin", CasaVoiceLive{URL: valid.URL, Token: valid.Token, CertificateSHA256: "wrong"}, false, CasaVoice{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := base
			cfg.Live = tt.live
			got, ok := cfg.RelaySettings()
			if ok != tt.ok {
				t.Fatalf("usable: %v", ok)
			}
			if ok {
				got.Live = CasaVoiceLive{}
				if got != tt.want {
					t.Fatalf("wrong relay settings")
				}
			}
		})
	}
}
