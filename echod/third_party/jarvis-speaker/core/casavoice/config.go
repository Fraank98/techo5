package casavoice

import (
	"net/url"
	"regexp"
)

// Config identifies one native Casa Voice endpoint and its pinned certificate.
type Config struct {
	URL               string
	DeviceID          string
	Token             string
	CertificateSHA256 string
}

var deviceID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)
var certificatePin = regexp.MustCompile(`^[0-9a-f]{64}$`)
var deviceToken = regexp.MustCompile(`^[A-Za-z0-9_-]{32,256}$`)

func (c Config) Ready() bool {
	u, err := url.Parse(c.URL)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" &&
		deviceID.MatchString(c.DeviceID) && deviceToken.MatchString(c.Token) && certificatePin.MatchString(c.CertificateSHA256)
}
