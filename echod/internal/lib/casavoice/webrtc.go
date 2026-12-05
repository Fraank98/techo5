package casavoice

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/opus"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"

	"github.com/HuskerMinion/techo5/echod/internal/lib/audio"
)

const (
	opusRate           = 48000
	opusFrameSamples   = 960 // 20 ms
	maxBufferedPackets = 600 // 12 seconds, never silently truncated
)

type WebRTC struct {
	client              *Client
	peer                *webrtc.PeerConnection
	track               *webrtc.TrackLocalStaticSample
	token               string
	encoder             *opus.Encoder
	up, down            *audio.Converter
	pending             []int16
	queue               chan []byte
	events              chan map[string]any
	pcm                 chan []int16
	opened              chan struct{}
	done                chan struct{}
	openOnce, closeOnce sync.Once
	sendMu              sync.Mutex
	remoteCodecs        []string
	encoded, sent       atomic.Int64
}

func DialWebRTC(ctx context.Context, client *Client, buffered bool) (*WebRTC, error) {
	encoder, err := opus.NewEncoder(opus.WithSampleRate(opusRate), opus.WithChannels(1), opus.WithApplication(opus.ApplicationVoIP))
	if err != nil {
		return nil, err
	}
	peer, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, err
	}
	w := &WebRTC{client: client, peer: peer, encoder: encoder, up: audio.NewConverter(16000, opusRate, 1),
		down: audio.NewConverter(opusRate, 16000, 1), queue: make(chan []byte, maxBufferedPackets),
		events: make(chan map[string]any, 64), pcm: make(chan []int16, 100), opened: make(chan struct{}), done: make(chan struct{})}
	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: opusRate, Channels: 2, SDPFmtpLine: "minptime=10;useinbandfec=1"}, "jarvis-mic", "jarvis")
	if err != nil {
		peer.Close()
		return nil, err
	}
	w.track = track
	if _, err = peer.AddTrack(track); err != nil {
		peer.Close()
		return nil, err
	}
	channel, err := peer.CreateDataChannel("oai-events", nil)
	if err != nil {
		peer.Close()
		return nil, err
	}
	channel.OnOpen(func() {
		slog.Info("casa voice: data channel open")
		w.openOnce.Do(func() { close(w.opened) })
	})
	channel.OnMessage(func(message webrtc.DataChannelMessage) {
		if message.IsString || len(message.Data) <= 1<<20 {
			var event map[string]any
			if json.Unmarshal(message.Data, &event) == nil {
				select {
				case w.events <- event:
				case <-w.done:
				}
			}
		}
	})
	peer.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		slog.Info("casa voice: remote track", "codec", remote.Codec().MimeType)
		go w.receive(remote)
	})
	peer.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) { slog.Info("casa voice: ICE", "state", state.String()) })
	peer.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		slog.Info("casa voice: connection", "state", state.String())
		if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateDisconnected {
			w.events <- map[string]any{"type": "transport.closed"}
		}
	})
	gathered := webrtc.GatheringCompletePromise(peer)
	offer, err := peer.CreateOffer(nil)
	if err != nil {
		peer.Close()
		return nil, err
	}
	if err = peer.SetLocalDescription(offer); err != nil {
		peer.Close()
		return nil, err
	}
	select {
	case <-gathered:
	case <-ctx.Done():
		peer.Close()
		return nil, ctx.Err()
	}
	local := peer.LocalDescription()
	session, err := client.Session(ctx, local.SDP, buffered)
	if err != nil {
		peer.Close()
		return nil, err
	}
	w.token = session.Token
	w.remoteCodecs = sdpCodecs(session.SDP)
	slog.Info("casa voice: remote codecs", "codecs", strings.Join(w.remoteCodecs, ","))
	if err = peer.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: session.SDP}); err != nil {
		w.stopProvider("client_error")
		peer.Close()
		return nil, err
	}
	go w.sendLoop()
	go func() {
		select {
		case <-w.opened:
		case <-time.After(15 * time.Second):
			w.stopProvider("client_error")
			select {
			case w.events <- map[string]any{"type": "error", "code": "data_channel_timeout"}:
			case <-w.done:
			}
		case <-w.done:
		}
	}()
	return w, nil
}

func (w *WebRTC) Token() string                 { return w.token }
func (w *WebRTC) Events() <-chan map[string]any { return w.events }
func (w *WebRTC) PCM() <-chan []int16           { return w.pcm }
func (w *WebRTC) Opened() <-chan struct{}       { return w.opened }
func (w *WebRTC) Closed() <-chan struct{}       { return w.done }

func (w *WebRTC) SendPCM16(frame []int16) error {
	w.sendMu.Lock()
	defer w.sendMu.Unlock()
	converted := w.up.Run(frame, nil)
	w.pending = append(w.pending, converted...)
	for len(w.pending) >= opusFrameSamples {
		pcm := make([]byte, 2*opusFrameSamples)
		for i, sample := range w.pending[:opusFrameSamples] {
			binary.LittleEndian.PutUint16(pcm[2*i:], uint16(sample))
		}
		w.pending = w.pending[opusFrameSamples:]
		packet := make([]byte, 1500)
		n, err := w.encoder.Encode(pcm, packet)
		if err != nil {
			return err
		}
		payload := append([]byte(nil), packet[:n]...)
		if w.encoded.Add(1) == 1 {
			slog.Info("casa voice: first Opus packet encoded")
		}
		select {
		case w.queue <- payload:
		case <-w.done:
			return fmt.Errorf("casa voice: session closed")
		default:
			return fmt.Errorf("casa voice: buffered audio limit exceeded")
		}
	}
	return nil
}

func (w *WebRTC) sendLoop() {
	select {
	case <-w.opened:
		slog.Info("casa voice: starting RTP sender", "queued", len(w.queue))
	case <-w.done:
		return
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	first := true
	for {
		select {
		case <-w.done:
			return
		case payload := <-w.queue:
			if !first {
				select {
				case <-ticker.C:
				case <-w.done:
					return
				}
			}
			first = false
			if err := w.track.WriteSample(media.Sample{Data: payload, Duration: 20 * time.Millisecond}); err != nil {
				slog.Error("casa voice: RTP send failed", "err", err, "remote_codecs", strings.Join(w.remoteCodecs, ","))
				w.stopProvider("client_error")
				return
			}
			if w.sent.Add(1) == 1 {
				slog.Info("casa voice: first RTP packet sent")
			}
		}
	}
}

func (w *WebRTC) receive(remote *webrtc.TrackRemote) {
	decoder, err := opus.NewDecoderWithOutput(opusRate, 1)
	if err != nil {
		return
	}
	for {
		packet, _, err := remote.ReadRTP()
		if err != nil {
			return
		}
		decoded := make([]int16, opusRate*120/1000)
		n, err := decoder.DecodeToInt16(packet.Payload, decoded)
		if err != nil || n <= 0 {
			continue
		}
		pcm := w.down.Run(decoded[:n], nil)
		if len(pcm) == 0 {
			continue
		}
		select {
		case w.pcm <- append([]int16(nil), pcm...):
		default:
		}
	}
}

func sdpCodecs(sdp string) []string {
	var out []string
	for _, line := range strings.Split(sdp, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "a=rtpmap:") {
			out = append(out, line)
		}
	}
	return out
}

func (w *WebRTC) stopProvider(reason string) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		_ = w.client.Stop(ctx, w.token, reason)
	}()
}

func (w *WebRTC) Close() {
	w.closeOnce.Do(func() { close(w.done); _ = w.peer.Close() })
}
