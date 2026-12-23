package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wook-WYL/pi-hub/internal/model"
)

func TestEventsWebSocketPushesState(t *testing.T) {
	s := testServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/events"
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial /ws/events: %v", err)
	}
	defer ws.Close()

	readState := func() map[string]any {
		t.Helper()
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, data, err := ws.ReadMessage()
		if err != nil {
			t.Fatalf("read event: %v", err)
		}
		var payload map[string]any
		if err := json.Unmarshal(data, &payload); err != nil {
			t.Fatalf("event json: %v", err)
		}
		if payload["type"] != "state" {
			t.Fatalf("event type: %v", payload["type"])
		}
		return payload
	}

	initial := readState()
	if _, ok := initial["status"]; !ok {
		t.Fatalf("initial event missing status: %v", initial)
	}
	// A newly discovered device must be pushed without polling.
	s.Discovery().IngestHeartbeat(model.Heartbeat{
		DeviceID: "rpi-ev", Hostname: "eventpi", EthIP: "192.168.137.42", AgentPort: 18080,
	}, "192.168.137.42")
	deadline := time.Now().Add(6 * time.Second)
	for {
		payload := readState()
		devices, _ := payload["devices"].([]any)
		found := false
		for _, d := range devices {
			if m, ok := d.(map[string]any); ok && m["hostname"] == "eventpi" {
				found = true
				if m["has_agent"] != true {
					t.Fatalf("has_agent should be true: %v", m)
				}
			}
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("device update was not pushed via /ws/events")
		}
	}
}
