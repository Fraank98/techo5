package config

import (
	"encoding/json"
	"net/url"
	"regexp"
)

// CasaVoice is the native Jarvis WebRTC satellite endpoint. The provider key
// remains on the home service; this token authenticates only this logical device.
type CasaVoice struct {
	URL               string        `json:"url,omitempty"`
	DeviceID          string        `json:"device_id,omitempty"`
	Token             string        `json:"token,omitempty"`
	CertificateSHA256 string        `json:"certificate_sha256,omitempty"`
	Live              CasaVoiceLive `json:"live,omitempty"`
}

type CasaVoiceLive struct {
	Enabled           bool   `json:"enabled,omitempty"`
	Gate              string `json:"gate,omitempty"`
	URL               string `json:"url,omitempty"`
	Token             string `json:"token,omitempty"`
	CertificateSHA256 string `json:"certificate_sha256,omitempty"`
}

func (c CasaVoice) MarshalJSON() ([]byte, error) {
	type fields CasaVoice
	var live *CasaVoiceLive
	if c.Live != (CasaVoiceLive{}) {
		live = &c.Live
	}
	return json.Marshal(struct {
		fields
		Live *CasaVoiceLive `json:"live,omitempty"`
	}{fields: fields(c), Live: live})
}

func (c CasaVoice) RelaySettings() (CasaVoice, bool) {
	live := c.Live
	if live.URL == "" && live.Token == "" && live.CertificateSHA256 == "" {
		return c, c.Ready()
	}
	if live.URL == "" || live.Token == "" || live.CertificateSHA256 == "" {
		return CasaVoice{}, false
	}
	settings := CasaVoice{URL: live.URL, DeviceID: c.DeviceID, Token: live.Token, CertificateSHA256: live.CertificateSHA256}
	return settings, settings.Ready()
}

var casaVoiceDevice = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)
var casaVoicePin = regexp.MustCompile(`^[0-9a-f]{64}$`)
var casaVoiceToken = regexp.MustCompile(`^[A-Za-z0-9_-]{32,256}$`)

func (c CasaVoice) Ready() bool {
	u, err := url.Parse(c.URL)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" &&
		casaVoiceDevice.MatchString(c.DeviceID) && casaVoiceToken.MatchString(c.Token) && casaVoicePin.MatchString(c.CertificateSHA256)
}

type CasaVoiceWriter struct{ st *Store }

func (w CasaVoiceWriter) Set(endpoint, device, pin string) error {
	return w.st.Update(func(c *Config) {
		if c.CasaVoice.DeviceID != device {
			c.CasaVoice.Live.Token = ""
		}
		if c.CasaVoice.URL != endpoint || c.CasaVoice.DeviceID != device {
			c.CasaVoice.Token = ""
		}
		c.CasaVoice.URL, c.CasaVoice.DeviceID, c.CasaVoice.CertificateSHA256 = endpoint, device, pin
	})
}
func (w CasaVoiceWriter) SetToken(token string) error {
	return w.st.Update(func(c *Config) { c.CasaVoice.Token = token })
}
