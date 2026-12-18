package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/mic"
	"github.com/gorilla/websocket"
)

// Hold admission longer than the outgoing queue can carry. The opening
// must keep the actual samples, without sending any before admission.
func TestLiveAudioDuringHeartbeat(t *testing.T) {
	soundingReply(t)
	c := idleTurn(t)
	b, _ := liveBackend()
	started := make(chan struct{})
	release := make(chan struct{})
	admitted := make(chan struct{})
	const frames = outDepth + 16
	// A click, 1.6 s of quiet, then speech. The relay must get both
	// sounds with the protected margins, not the whole quiet gap.
	const historyFrames = 1 + 10 + 20 + 1
	got := make(chan []byte, frames+historyFrames)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/satellite/v1/heartbeat":
			close(started)
			<-release
			close(admitted)
			_, _ = w.Write([]byte(`{"commands":[]}`))
		case "/satellite/v1/live":
			select {
			case <-admitted:
			default:
				t.Error("relay opened before heartbeat")
				return
			}
			conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			if _, _, err = conn.ReadMessage(); err != nil {
				return
			}
			if err := conn.WriteJSON(map[string]string{"type": "ready", "session": "trial"}); err != nil {
				return
			}
			for range frames + historyFrames {
				kind, data, err := conn.ReadMessage()
				if err != nil || kind != websocket.BinaryMessage {
					return
				}
				got <- data
			}
		}
	}))
	defer server.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	pin := sha256.Sum256(server.Certificate().Raw)
	liveTestConfig(t, config.CasaVoice{URL: server.URL, DeviceID: "test", Token: strings.Repeat("x", 32),
		CertificateSHA256: hex.EncodeToString(pin[:]), Live: config.CasaVoiceLive{Enabled: true, Gate: "raw"}})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); c.sends(ctx) }()
	defer func() {
		cancel()
		<-done
		b.engine.Stop("user")
	}()
	c.send("start", func() error { return b.Start("") })
	awaitValue(t, started)
	history := make([]int16, 81*mic.FrameSamples)
	history[0] = 8000
	history = append(history, frameAt(voiceLevel)...)
	closed := make(chan []int16)
	close(closed)
	c.pump(ctx, b, 0, false, false, false, "live", -1, 0, history, closed)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for i := range frames {
		<-ticker.C
		c.sendAudio(b, encode(nil, frameAt(voiceLevel+i)))
	}
	close(release)
	if lost := c.audioDropped.Load(); lost != 0 {
		t.Fatalf("heartbeat cost %d of %d frames", lost, frames)
	}
	for i := range historyFrames {
		want := make([]int16, mic.FrameSamples)
		switch i {
		case 0:
			want[0] = 8000
		case historyFrames - 1:
			want = frameAt(voiceLevel)
		}
		if string(awaitValue(t, got)) != string(encode(nil, want)) {
			t.Fatalf("wrong history at frame %d", i)
		}
	}
	for i := range frames {
		data := awaitValue(t, got)
		if string(data) != string(encode(nil, frameAt(voiceLevel+i))) {
			t.Fatalf("wrong audio at frame %d", i)
		}
	}
}
