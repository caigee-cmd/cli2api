package devin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestDefaultCloudHTTPClientAppliesDialGuard(t *testing.T) {
	prev := providers.CloudDialGuardExempt.Load()
	providers.CloudDialGuardExempt.Store(false)
	t.Cleanup(func() { providers.CloudDialGuardExempt.Store(prev) })

	got := defaultCloudHTTPClient(time.Second)
	if got.CheckRedirect == nil {
		t.Fatal("expected CheckRedirect")
	}
	if err := got.CheckRedirect(&http.Request{}, nil); err != http.ErrUseLastResponse {
		t.Fatalf("CheckRedirect=%v want ErrUseLastResponse", err)
	}
	switch rt := got.Transport.(type) {
	case *http.Transport:
		if _, err := rt.DialContext(context.Background(), "tcp", "169.254.169.254:443"); err == nil {
			t.Fatal("expected dial guard to block link-local metadata")
		}
	default:
		req, err := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := got.Transport.RoundTrip(req); err == nil {
			t.Fatal("expected pinning RoundTripper to block link-local metadata")
		}
	}
}

func TestCatalogHTTPClientRejectsRedirects(t *testing.T) {
	if catalogHTTPClient == nil || catalogHTTPClient.CheckRedirect == nil {
		t.Fatal("expected CheckRedirect on catalogHTTPClient")
	}
	if err := catalogHTTPClient.CheckRedirect(&http.Request{}, nil); err != http.ErrUseLastResponse {
		t.Fatalf("CheckRedirect=%v want ErrUseLastResponse", err)
	}
}

func TestAcceptCallbackDoesNotHoldMutexAcrossExchange(t *testing.T) {
	release := make(chan struct{})
	var exchangeStarted sync.WaitGroup
	exchangeStarted.Add(1)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != PathAuthToken {
			http.NotFound(w, r)
			return
		}
		exchangeStarted.Done()
		<-release
		_ = json.NewEncoder(w).Encode(map[string]string{"token": "tok-from-exchange"})
	}))
	defer server.Close()

	client := NewClient(&memStore{})
	client.SetBases("", server.URL, "")
	pkce, err := GeneratePKCE()
	if err != nil {
		t.Fatal(err)
	}
	client.mu.Lock()
	client.pending["a1"] = &loginPending{
		pkce:      pkce,
		state:     "st",
		createdAt: time.Now(),
	}
	client.mu.Unlock()

	done := make(chan error, 1)
	go func() {
		done <- client.acceptCallback(context.Background(), "https://example/?code=abc&state=st")
	}()

	exchangeStarted.Wait()
	unlocked := make(chan struct{})
	go func() {
		client.mu.Lock()
		close(unlocked)
		client.mu.Unlock()
	}()
	select {
	case <-unlocked:
	case <-time.After(2 * time.Second):
		t.Fatal("mutex held across token exchange")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	client.mu.Lock()
	pending := client.pending["a1"]
	client.mu.Unlock()
	if pending == nil || !pending.done || pending.credential.SessionToken == "" {
		t.Fatalf("pending=%#v", pending)
	}
}
