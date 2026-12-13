package casavoice

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/opus"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/zaf/g711"
)

// TestWebRTC microphone path uses a real Pion peer, not a provider. It verifies
// SDP/ICE, the events channel and the first buffered PCM packets.
func TestWebRTCMicrophoneAndEvents(t *testing.T) {
	if testing.Short() {
		t.Skip("WebRTC integration")
	}
	peer, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	playback, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: opusRate, Channels: 2}, "jarvis-reply", "jarvis")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = peer.AddTrack(playback); err != nil {
		t.Fatal(err)
	}
	var decoded atomic.Int64
	var energy atomic.Uint64
	decoder, err := opus.NewDecoderWithOutput(opusRate, 1)
	if err != nil {
		t.Fatal(err)
	}
	peer.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		go func() {
			for {
				packet, _, err := track.ReadRTP()
				if err != nil {
					return
				}
				if track.Codec().MimeType == webrtc.MimeTypePCMU {
					raw := g711.DecodeUlaw(packet.Payload)
					decoded.Add(int64(len(raw) / 2))
					for i := 0; i < len(raw); i += 2 {
						sample := int16(binary.LittleEndian.Uint16(raw[i:]))
						if sample < 0 {
							sample = -sample
						}
						energy.Add(uint64(sample))
					}
					continue
				}
				pcm := make([]int16, opusRate*120/1000)
				n, err := decoder.DecodeToInt16(packet.Payload, pcm)
				if err == nil {
					decoded.Add(int64(n))
					for _, sample := range pcm[:n] {
						if sample < 0 {
							sample = -sample
						}
						energy.Add(uint64(sample))
					}
				}
			}
		}()
	})
	peer.OnDataChannel(func(channel *webrtc.DataChannel) {
		channel.OnOpen(func() { _ = channel.SendText(`{"type":"session.updated"}`) })
	})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "read", 400)
			return
		}
		sdp := string(body)
		if err := peer.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sdp}); err != nil {
			t.Error(err)
			http.Error(w, "offer", 400)
			return
		}
		answer, err := peer.CreateAnswer(nil)
		if err != nil {
			t.Error(err)
			http.Error(w, "answer", 500)
			return
		}
		if err = peer.SetLocalDescription(answer); err != nil {
			t.Error(err)
			http.Error(w, "local", 500)
			return
		}
		gathered := webrtc.GatheringCompletePromise(peer)
		select {
		case <-gathered:
		case <-time.After(5 * time.Second):
			http.Error(w, "gather", 500)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sdp": peer.LocalDescription().SDP, "session_token": "synthetic"})
		go func() {
			encoder, e := opus.NewEncoder(opus.WithSampleRate(opusRate), opus.WithChannels(1))
			if e != nil {
				return
			}
			for n := 0; n < 10; n++ {
				pcm := make([]byte, 2*opusFrameSamples)
				for i := 0; i < opusFrameSamples; i++ {
					sample := int16((i % 40) * 50)
					pcm[2*i] = byte(sample)
					pcm[2*i+1] = byte(sample >> 8)
				}
				packet := make([]byte, 1500)
				size, e := encoder.Encode(pcm, packet)
				if e != nil {
					return
				}
				if e = playback.WriteSample(media.Sample{Data: packet[:size], Duration: 20 * time.Millisecond}); e != nil {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
		}()
	}))
	defer server.Close()
	client, err := NewClient(testSettings(server))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	session, err := DialWebRTC(ctx, client, true)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	select {
	case <-session.Opened():
	case <-ctx.Done():
		t.Fatal("data channel did not open")
	}
	select {
	case event := <-session.Events():
		if event["type"] != "session.updated" {
			t.Fatalf("event %+v", event)
		}
	case <-ctx.Done():
		t.Fatal("session event missing")
	}
	for i := 0; i < 100; i++ {
		frame := make([]int16, 320)
		for j := range frame {
			frame[j] = int16((j % 40) * 50)
		}
		if err := session.SendPCM16(frame); err != nil {
			t.Fatal(err)
		}
	}
	for decoded.Load() < 960 {
		select {
		case <-ctx.Done():
			t.Fatal("no decoded microphone audio")
		default:
			time.Sleep(20 * time.Millisecond)
		}
	}
	if decoded.Load() < 960 {
		t.Fatalf("only %d samples", decoded.Load())
	}
	if energy.Load() == 0 {
		t.Fatal("decoded microphone audio is silent")
	}
	select {
	case pcm := <-session.PCM():
		if len(pcm) == 0 {
			t.Fatal("empty playback")
		}
	case <-ctx.Done():
		t.Fatal("no decoded playback audio")
	}
}
