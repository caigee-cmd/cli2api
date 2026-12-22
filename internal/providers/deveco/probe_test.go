package deveco

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func newDeadServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	return server
}

func TestProbeReady(t *testing.T) {
	client, store := newTestClient(t, newDeadServer(t))
	health, err := client.Probe(context.Background(), "acct")
	if err != nil {
		t.Fatal(err)
	}
	if !health.Ready || !health.Hot || health.UID != "uid-1" {
		t.Fatalf("health = %+v", health)
	}
	_ = store
}

func TestProbeMissingCredential(t *testing.T) {
	client, _ := newTestClient(t, newDeadServer(t))
	client.store.(*memoryStore).credentials = map[string][]byte{}
	health, err := client.Probe(context.Background(), "acct")
	if err != nil {
		t.Fatal(err)
	}
	if health.Ready || health.LastError == "" {
		t.Fatalf("missing credential health = %+v", health)
	}
}

func TestQuotaIsNil(t *testing.T) {
	client, _ := newTestClient(t, newDeadServer(t))
	quota, err := client.Quota(context.Background(), "acct")
	if quota != nil || err != nil {
		t.Fatalf("quota = %v, %v", quota, err)
	}
	if client.QuotaSupported() {
		t.Fatal("DevEco must advertise that it has no quota endpoint")
	}
}
