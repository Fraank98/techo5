// Package casavoice implements the authenticated native Casa Voice satellite API.
package casavoice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type Client struct {
	base, id, token string
	http            *http.Client
}

type Session struct {
	SDP   string `json:"sdp"`
	Token string `json:"session_token"`
}

type Command struct {
	ID        string         `json:"id"`
	Action    string         `json:"action"`
	Arguments map[string]any `json:"arguments"`
}

type heartbeatResponse struct {
	Commands            []Command `json:"commands"`
	HeartbeatIntervalMS int       `json:"heartbeat_interval_ms"`
}

func NewClient(settings Config) (*Client, error) {
	if !settings.Ready() {
		return nil, fmt.Errorf("casa voice: invalid configuration")
	}
	pin, err := hex.DecodeString(settings.CertificateSHA256)
	if err != nil {
		return nil, err
	}
	// TECHO5 wraps http.DefaultTransport for its diagnostics switch. Build an
	// independent transport rather than asserting that global wrapper's type.
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true}
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12, //nolint:gosec // replaced by exact certificate pinning below
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return fmt.Errorf("casa voice: empty certificate chain")
			}
			cert, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return err
			}
			now := time.Now()
			if now.Before(cert.NotBefore) || now.After(cert.NotAfter) {
				return fmt.Errorf("casa voice: certificate expired")
			}
			sum := sha256.Sum256(rawCerts[0])
			if subtle.ConstantTimeCompare(sum[:], pin) != 1 {
				return fmt.Errorf("casa voice: certificate pin mismatch")
			}
			return nil
		}}
	return &Client{base: strings.TrimRight(settings.URL, "/"), id: settings.DeviceID, token: settings.Token,
		http: &http.Client{Transport: transport, Timeout: 45 * time.Second}}, nil
}

func (c *Client) request(ctx context.Context, method, path, contentType string, body []byte, headers map[string]string, target any) error {
	if !casaVoicePath(path) {
		return fmt.Errorf("casa voice: invalid path")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/satellite/v1/"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("X-Satellite-Id", c.id)
	req.Header.Set("Authorization", "Bearer "+c.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	response, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusCreated {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return fmt.Errorf("casa voice: HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 131073))
	if err != nil {
		return err
	}
	if len(data) > 131072 {
		return fmt.Errorf("casa voice: response too large")
	}
	if target == nil {
		return nil
	}
	if err := json.Unmarshal(data, target); err != nil {
		return fmt.Errorf("casa voice: invalid response")
	}
	return nil
}

func casaVoicePath(path string) bool {
	switch path {
	case "config", "session", "status", "stop", "heartbeat", "ack", "first-turn-presence", "first-turn-transcript", "live":
		return true
	}
	return false
}

func (c *Client) Dial(ctx context.Context, path string) (*websocket.Conn, error) {
	if !casaVoicePath(path) {
		return nil, fmt.Errorf("casa voice: invalid path")
	}
	headers := http.Header{}
	headers.Set("X-Satellite-Id", c.id)
	headers.Set("Authorization", "Bearer "+c.token)
	transport := c.http.Transport.(*http.Transport)
	dialer := websocket.Dialer{Proxy: transport.Proxy, TLSClientConfig: transport.TLSClientConfig, NetDialContext: transport.DialContext}
	conn, response, err := dialer.DialContext(ctx, "wss"+strings.TrimPrefix(c.base, "https")+"/satellite/v1/"+path, headers)
	if response != nil && response.Body != nil {
		response.Body.Close()
	}
	return conn, err
}

func (c *Client) Session(ctx context.Context, sdp string, buffered bool) (Session, error) {
	var session Session
	headers := map[string]string{}
	if buffered {
		headers["X-Jarvis-Opening-Audio"] = "omit"
	}
	err := c.request(ctx, http.MethodPost, "session", "application/sdp", []byte(sdp), headers, &session)
	if err != nil {
		return session, err
	}
	if session.SDP == "" || session.Token == "" {
		return session, fmt.Errorf("casa voice: incomplete session")
	}
	return session, nil
}

func (c *Client) Heartbeat(ctx context.Context, telemetry map[string]any) ([]Command, error) {
	body, _ := json.Marshal(map[string]any{"telemetry": telemetry})
	var response heartbeatResponse
	if err := c.request(ctx, http.MethodPost, "heartbeat", "application/json", body, nil, &response); err != nil {
		return nil, err
	}
	return response.Commands, nil
}

func (c *Client) Ack(ctx context.Context, id string, ok bool, code string) error {
	body, _ := json.Marshal(map[string]any{"command_id": id, "ok": ok, "error": code})
	return c.request(ctx, http.MethodPost, "ack", "application/json", body, nil, nil)
}

func (c *Client) Presence(ctx context.Context, open bool) error {
	body, _ := json.Marshal(map[string]bool{"privacy_open": open})
	return c.request(ctx, http.MethodPost, "first-turn-presence", "application/json", body, nil, nil)
}

type Transcript struct {
	Text  string         `json:"text"`
	Clock map[string]any `json:"clock"`
}

func (c *Client) Transcribe(ctx context.Context, pcm []byte) (Transcript, error) {
	var result Transcript
	if len(pcm) < 2 || len(pcm)%2 != 0 || len(pcm) > 16000*2*12 {
		return result, fmt.Errorf("casa voice: invalid first-turn PCM")
	}
	err := c.request(ctx, http.MethodPost, "first-turn-transcript", "application/octet-stream", pcm, nil, &result)
	if err == nil && result.Text == "" {
		return result, fmt.Errorf("casa voice: empty first-turn transcript")
	}
	return result, err
}

func (c *Client) Stop(ctx context.Context, token, reason string) error {
	body, _ := json.Marshal(map[string]any{"session_token": token, "reason": reason})
	return c.request(ctx, http.MethodPost, "stop", "application/json", body, nil, nil)
}
