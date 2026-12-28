package meta

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestChatNonStreamRemintsOnceOn401(t *testing.T) {
	var mintCalls atomic.Int32
	var chatCalls atomic.Int32
	chat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := chatCalls.Add(1)
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if n == 1 {
			if auth != "key-old" {
				t.Errorf("first chat bearer = %q", auth)
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"expired"}`)
			return
		}
		if auth != "key-new" {
			t.Errorf("retry chat bearer = %q", auth)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}]}}\n\n")
	}))
	defer chat.Close()

	mint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mintCalls.Add(1)
		if got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); got != "dca:alive" {
			t.Errorf("mint Authorization = %q", r.Header.Get("Authorization"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"api_key": "key-new", "base_url": chat.URL, "user_email": "u@example.com",
		})
	}))
	defer mint.Close()

	store := newFakeStore()
	store.addAccount("a1")
	store.setCredential("a1", Credential{
		Format: CredentialFormatOAuth, APIKey: "key-old", DCAToken: "dca:alive", BaseURL: chat.URL,
	})
	client := NewClient(store)
	client.mintURL = mint.URL

	outcome, err := client.ChatNonStream(context.Background(), "a1", translate.ChatRequest{
		Model:    "Llama-4-Maverick-17B-128E-Instruct",
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("ChatNonStream: %v", err)
	}
	_ = outcome
	if mintCalls.Load() != 1 {
		t.Fatalf("mint calls = %d, want 1", mintCalls.Load())
	}
	if chatCalls.Load() != 2 {
		t.Fatalf("chat calls = %d, want 2", chatCalls.Load())
	}
	cred, err := client.loadCredential(context.Background(), "a1")
	if err != nil {
		t.Fatal(err)
	}
	if cred.APIKey != "key-new" {
		t.Fatalf("saved api_key = %q, want key-new", cred.APIKey)
	}
}

func TestForceRemintReusesPeerRotatedKey(t *testing.T) {
	var mintCalls atomic.Int32
	mint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mintCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"api_key": "key-from-mint"})
	}))
	defer mint.Close()

	store := newFakeStore()
	store.addAccount("a1")
	store.setCredential("a1", Credential{
		Format: CredentialFormatOAuth, APIKey: "key-new", DCAToken: "dca:alive",
	})
	client := NewClient(store)
	client.mintURL = mint.URL

	got, err := client.forceRemint(context.Background(), "a1", "key-old")
	if err != nil {
		t.Fatal(err)
	}
	if got.APIKey != "key-new" {
		t.Fatalf("APIKey = %q, want peer key-new", got.APIKey)
	}
	if mintCalls.Load() != 0 {
		t.Fatalf("mint calls = %d, want 0 (peer already rotated)", mintCalls.Load())
	}
}

func TestChatNonStreamKeyOnlyDoesNotRemint(t *testing.T) {
	var mintCalls atomic.Int32
	mint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mintCalls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"api_key":"x"}`)
	}))
	defer mint.Close()

	chat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"no"}`)
	}))
	defer chat.Close()

	store := newFakeStore()
	store.addAccount("a1")
	store.setCredential("a1", Credential{Format: CredentialFormatKey, APIKey: "pasted", BaseURL: chat.URL})
	client := NewClient(store)
	client.mintURL = mint.URL

	_, err := client.ChatNonStream(context.Background(), "a1", translate.ChatRequest{
		Model: "Llama-4-Maverick-17B-128E-Instruct", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err == nil {
		t.Fatal("expected auth error")
	}
	if mintCalls.Load() != 0 {
		t.Fatalf("mint calls = %d, want 0 for key-only", mintCalls.Load())
	}
}
