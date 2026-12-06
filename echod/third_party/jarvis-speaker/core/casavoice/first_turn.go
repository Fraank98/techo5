package casavoice

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var onlyJarvis = regexp.MustCompile(`(?i)^(?:ehi |hey )?jarvis[.!?, ]*$`)

// SubmitFirstTurn uses Mimir's paired ASR route and enqueues the resulting text
// into the same Realtime WebRTC session, as the Echo Plus adapter does.
func SubmitFirstTurn(ctx context.Context, client *Client, session *WebRTC, clip []int16) error {
	if len(clip) < 1 || len(clip) > 16000*12 {
		return fmt.Errorf("casa voice: invalid first-turn clip")
	}
	pcm := make([]byte, 2*len(clip))
	for i, sample := range clip {
		binary.LittleEndian.PutUint16(pcm[2*i:], uint16(sample))
	}
	if err := client.Presence(ctx, true); err != nil {
		return err
	}
	defer func() {
		release, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = client.Presence(release, false)
	}()
	result, err := client.Transcribe(ctx, pcm)
	if err != nil {
		return err
	}
	messages, err := firstTurnMessages(result)
	if err != nil {
		return err
	}
	for _, message := range messages {
		if err := session.SendJSON(message); err != nil {
			return err
		}
	}
	return nil
}

func firstTurnMessages(result Transcript) ([]any, error) {
	text := strings.TrimSpace(result.Text)
	if text == "" || len(text) > 2048 {
		return nil, fmt.Errorf("casa voice: invalid first-turn text")
	}
	response := map[string]any{}
	if matched, ok := result.Clock["matched"].(bool); ok && matched {
		speech, _ := result.Clock["speech"].(string)
		if strings.TrimSpace(speech) == "" || len(speech) > 512 {
			return nil, fmt.Errorf("casa voice: invalid clock speech")
		}
		response["tool_choice"] = "none"
		response["instructions"] = "Pronuncia esattamente questa frase in italiano, senza aggiungere altro: " + speech
	} else if onlyJarvis.MatchString(text) {
		response["tool_choice"] = "none"
		response["instructions"] = "Di soltanto: Dimmi."
	}
	random := make([]byte, 10)
	if _, err := rand.Read(random); err != nil {
		return nil, err
	}
	suffix := hex.EncodeToString(random)
	item := map[string]any{"id": "item_txt_" + suffix, "type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": text}}}
	return []any{
		map[string]any{"type": "conversation.item.create", "event_id": "evt_txt_" + suffix, "item": item},
		map[string]any{"type": "response.create", "event_id": "evt_rep_" + suffix, "response": response},
	}, nil
}
