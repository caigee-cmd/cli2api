package trae

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestChatStreamRawPreservesTopPStopAndUnknown(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", RefreshToken: "rt", UID: "u1", Domain: DomainCN, ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}}
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathModels {
			_ = json.NewEncoder(w).Encode(map[string]any{"config_info_list": []map[string]any{{
				"config_name": "glm-5.2", "display_config": map[string]any{"display_name": "GLM-5.2"},
			}}})
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(soloSSE))
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}

	raw := json.RawMessage(`{
		"model":"client-model",
		"messages":[{"role":"user","content":"hi"}],
		"top_p":0.55,
		"stop":["END"],
		"custom_vendor_flag":true,
		"temperature":0.2
	}`)
	resp, _, err := client.ChatStreamRaw(context.Background(), "acc1", raw, translate.ChatRequest{Model: "glm-5.2"}, providers.RequestOptions{Model: "glm-5.2"})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)

	if got["top_p"] != 0.55 {
		t.Fatalf("top_p=%v want 0.55", got["top_p"])
	}
	stops, _ := got["stop"].([]any)
	if len(stops) != 1 || stops[0] != "END" {
		t.Fatalf("stop=%v", got["stop"])
	}
	if got["custom_vendor_flag"] != true {
		t.Fatalf("unknown member dropped: %v", got["custom_vendor_flag"])
	}
	if got["model"] != "glm-5.2" && got["config_name"] != "glm-5.2" {
		t.Fatalf("model rewrite missing: %v", got)
	}
}

func TestChatStreamRawEmptyReturnsUnsupported(t *testing.T) {
	client := NewClient(&memStore{items: map[string][]byte{}})
	_, _, err := client.ChatStreamRaw(context.Background(), "acc1", nil, translate.ChatRequest{}, providers.RequestOptions{})
	if err != providers.ErrUnsupported {
		t.Fatalf("err=%v want ErrUnsupported", err)
	}
}

func TestChatRequestForwardsTopPAndStop(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", RefreshToken: "rt", UID: "u1", Domain: DomainCN, ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}}
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathModels {
			_ = json.NewEncoder(w).Encode(map[string]any{"config_info_list": []map[string]any{{
				"config_name": "glm-5.2", "display_config": map[string]any{"display_name": "GLM-5.2"},
			}}})
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(soloSSE))
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}
	_, err := client.ChatNonStream(context.Background(), "acc1", translate.ChatRequest{
		Model: "glm-5.2",
		TopP:  json.RawMessage(`0.4`),
		Stop:  json.RawMessage(`["STOP"]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["top_p"] != 0.4 {
		t.Fatalf("top_p=%v", got["top_p"])
	}
	stops, _ := got["stop"].([]any)
	if len(stops) != 1 || stops[0] != "STOP" {
		t.Fatalf("stop=%v", got["stop"])
	}
}

func TestChatStreamPrefersSoloOutputFinishWhenDoneMissing(t *testing.T) {
	stream := "event: metadata\ndata: {\"model\":\"solo-model\"}\n\n" +
		"event: output\ndata: {\"response\":\"hi\",\"finish_reason\":\"length\"}\n\n" +
		"event: token_usage\ndata: {\"prompt_tokens\":9,\"completion_tokens\":1,\"cache_read_tokens\":2,\"vendor_extra\":7}\n\n"
	payload, _ := Credential{AccessToken: "at", RefreshToken: "rt", UID: "u1", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathModels {
			_ = json.NewEncoder(w).Encode(map[string]any{"config_info_list": []map[string]any{{
				"config_name": "glm-5.2", "display_config": map[string]any{"display_name": "GLM-5.2"},
			}}})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(stream))
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}
	resp, _, err := client.ChatStream(context.Background(), "acc1", translate.ChatRequest{Model: "glm-5.2"})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	text := string(body)
	if !strings.Contains(text, `"finish_reason":"length"`) {
		t.Fatalf("want Solo length finish, got %s", text)
	}
	if !strings.Contains(text, `"model":"solo-model"`) {
		t.Fatalf("want Solo metadata model, got %s", text)
	}
	if !strings.Contains(text, `"cache_read_tokens":2`) || !strings.Contains(text, `"vendor_extra":7`) {
		t.Fatalf("want passthrough token_usage members, got %s", text)
	}
}
