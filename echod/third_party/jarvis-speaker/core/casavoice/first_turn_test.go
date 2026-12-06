package casavoice

import (
	"strings"
	"testing"
)

func TestFirstTurnMessages(t *testing.T) {
	messages, err := firstTurnMessages(Transcript{Text: "che ore sono?"})
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 {
		t.Fatal("message count")
	}
	created := messages[0].(map[string]any)
	item := created["item"].(map[string]any)
	content := item["content"].([]any)[0].(map[string]any)
	if content["text"] != "che ore sono?" {
		t.Fatal(content)
	}
	response := messages[1].(map[string]any)["response"].(map[string]any)
	if len(response) != 0 {
		t.Fatal(response)
	}
}

func TestFirstTurnOnlyJarvisAndClock(t *testing.T) {
	messages, err := firstTurnMessages(Transcript{Text: "Jarvis"})
	if err != nil {
		t.Fatal(err)
	}
	response := messages[1].(map[string]any)["response"].(map[string]any)
	if response["instructions"] != "Di soltanto: Dimmi." {
		t.Fatal(response)
	}
	messages, err = firstTurnMessages(Transcript{Text: "che ore sono?", Clock: map[string]any{"matched": true, "speech": "Sono le cinque."}})
	if err != nil {
		t.Fatal(err)
	}
	response = messages[1].(map[string]any)["response"].(map[string]any)
	if response["tool_choice"] != "none" {
		t.Fatal(response)
	}
	if !strings.Contains(response["instructions"].(string), "Sono le cinque.") {
		t.Fatal(response)
	}
}

func TestFirstTurnRejectsEmptyText(t *testing.T) {
	if _, err := firstTurnMessages(Transcript{}); err == nil {
		t.Fatal("empty text accepted")
	}
}
