package deveco

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

type devecoRoundTripFunc func(*http.Request) (*http.Response, error)

func (f devecoRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestForceRefreshReusesPeerRotatedAccessToken(t *testing.T) {
	store := &memoryStore{
		accounts:    map[string]accounts.Account{"acct": {ID: "acct", Provider: "deveco", ProviderRegion: "cn"}},
		credentials: map[string][]byte{},
		secrets:     map[string]string{},
	}
	jwt := makeJWT("u-1", "tester", "CN", time.Now().Add(time.Hour).Unix())
	rotated := testCredential()
	rotated.JWTToken = jwt
	rotated.AccessToken = "access-2"
	rotated.RefreshToken = "refresh-2"
	payload, _ := rotated.Encode()
	store.credentials["acct"] = payload
	client := NewClient(store)
	client.http = &http.Client{Transport: devecoRoundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("refresh must not run when peer already rotated")
		return nil, fmt.Errorf("unreachable")
	})}
	stale := testCredential()
	stale.JWTToken = jwt
	stale.AccessToken = "access-1"
	got, err := client.singleFlightRefresh(context.Background(), "acct", stale, true)
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "access-2" || got.RefreshToken != "refresh-2" {
		t.Fatalf("got %+v", got)
	}
}
