package codec_test

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/codec"
)

func TestDecodeChatKeepsRawBodyAndExtras(t *testing.T) {
	src := []byte(`{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}],"foo":1}`)
	req, err := codec.DecodeChat(src)
	if err != nil {
		t.Fatal(err)
	}
	if req.Params.Model != "m" || !req.Params.Presence.Stream || req.Params.Stream.Value {
		t.Fatalf("params=%+v", req.Params)
	}
	if string(req.RawBody) != string(src) {
		t.Fatalf("raw body changed: %s", req.RawBody)
	}
	if string(req.Extras["foo"]) != "1" {
		t.Fatalf("extras=%v", req.Extras)
	}
}

func TestDecodeRejectsMalformedJSON(t *testing.T) {
	if _, err := codec.DecodeChat([]byte(`{`)); err == nil {
		t.Fatal("DecodeChat accepted malformed JSON")
	}
	if _, err := codec.DecodeMessages([]byte(`{`)); err == nil {
		t.Fatal("DecodeMessages accepted malformed JSON")
	}
	if _, err := codec.DecodeResponses([]byte(`{`)); err == nil {
		t.Fatal("DecodeResponses accepted malformed JSON")
	}
}
