package kiro

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"
)

type kiroRoundTripFunc func(*http.Request) (*http.Response, error)

func (f kiroRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestForceRefreshReusesPeerRotatedAccessToken(t *testing.T) {
	rotated := Credential{
		AccessToken:  "access-2",
		RefreshToken: "refresh-2",
		AuthMethod:   "social",
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
	}
	store := &memStore{payload: mustCred(t, rotated)}
	client := NewClient(store)
	client.http = &http.Client{Transport: kiroRoundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("refresh must not run when peer already rotated")
		return nil, fmt.Errorf("unreachable")
	})}
	got, err := client.forceRefresh(context.Background(), "acc", "access-old")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "access-2" || got.RefreshToken != "refresh-2" {
		t.Fatalf("got %+v", got)
	}
}
