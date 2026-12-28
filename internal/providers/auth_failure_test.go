package providers

import (
	"errors"
	"testing"
)

type markerAuth struct{ msg string }

func (e markerAuth) Error() string     { return e.msg }
func (e markerAuth) AuthFailure() bool { return true }

func TestIsAuthFailure(t *testing.T) {
	if IsAuthFailure(nil) || IsAuthFailure(errors.New("nope")) {
		t.Fatal("non-auth must be false")
	}
	if !IsAuthFailure(&Error{Kind: kindAuth, Message: "dead"}) {
		t.Fatal("*Error KindAuth must match")
	}
	if !IsAuthFailure(markerAuth{msg: "401"}) {
		t.Fatal("AuthFailure() marker must match")
	}
}

func TestNativeModelMapSkipsSelf(t *testing.T) {
	got := NativeModelMap([]ModelInfo{
		{PublicModel: "glm-5.2", NativeModel: "glm-5.2"},
		{PublicModel: "Claude-4", NativeModel: "claude-4-mapped"},
	})
	if _, ok := got["glm-5.2"]; ok {
		t.Fatalf("self map leaked: %#v", got)
	}
	if got["claude-4"] != "claude-4-mapped" {
		t.Fatalf("got %#v", got)
	}
}
