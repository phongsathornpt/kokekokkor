package translator

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
)

func TestRealtimeSessionBridgeRequiresSetupAndAck(t *testing.T) {
	bridge := NewRealtimeSessionBridge("gemini-live-target")

	if _, err := bridge.ClientMessage([]byte(`{"type":"conversation.item.create","item":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`)); !errors.Is(err, ErrRealtimeSetupRequired) {
		t.Fatalf("content before setup error = %v, want %v", err, ErrRealtimeSetupRequired)
	}

	messages, err := bridge.ClientMessage([]byte(`{"type":"session.update","session":{"model":"source-model","instructions":"be concise","output_modalities":["text"]}}`))
	if err != nil {
		t.Fatalf("session update error = %v", err)
	}
	if len(messages) != 1 {
		t.Fatalf("setup message count = %d", len(messages))
	}
	var setup map[string]json.RawMessage
	if err := json.Unmarshal(messages[0], &setup); err != nil {
		t.Fatalf("decode setup: %v", err)
	}
	if _, ok := setup["setup"]; !ok {
		t.Fatalf("Gemini setup payload = %s", messages[0])
	}

	if _, err := bridge.ClientMessage([]byte(`{"type":"conversation.item.create","item":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`)); !errors.Is(err, ErrRealtimeSetupPending) {
		t.Fatalf("content before setupComplete error = %v, want %v", err, ErrRealtimeSetupPending)
	}

	messages, err = bridge.ServerMessage([]byte(`{"setupComplete":{}}`))
	if err != nil {
		t.Fatalf("setupComplete error = %v", err)
	}
	if len(messages) != 0 || !bridge.SetupComplete() {
		t.Fatalf("setupComplete outputs = %d, state = %v", len(messages), bridge.SetupComplete())
	}

	messages, err = bridge.ClientMessage([]byte(`{"type":"conversation.item.create","item":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`))
	if err != nil {
		t.Fatalf("item create error = %v", err)
	}
	if len(messages) != 1 || !json.Valid(messages[0]) {
		t.Fatalf("Gemini clientContent = %q", messages)
	}
}

func TestRealtimeSessionBridgeConcurrentUse(t *testing.T) {
	bridge := NewRealtimeSessionBridge("gemini-live-target")
	if _, err := bridge.ClientMessage([]byte(`{"type":"session.update","session":{"output_modalities":["text"]}}`)); err != nil {
		t.Fatalf("setup error = %v", err)
	}
	if _, err := bridge.ServerMessage([]byte(`{"setupComplete":{}}`)); err != nil {
		t.Fatalf("setupComplete error = %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = bridge.ClientMessage([]byte(`{"type":"response.create"}`))
			_, _ = bridge.ServerMessage([]byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"hi"}]}}}`))
		}()
	}
	wg.Wait()
}
