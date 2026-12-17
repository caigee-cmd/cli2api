package codec_test

import (
	"encoding/json"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/codec"
	"github.com/caigee-cmd/cli2api/internal/core/ir"
)

func TestDecodeEncodeIdentity(t *testing.T) {
	src := []byte(`{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}],"foo":1}`)
	req, err := codec.DecodeChat(src)
	if err != nil {
		t.Fatal(err)
	}
	if req.Params.Model != "m" || !req.Params.Presence.Stream {
		t.Fatalf("params=%+v", req.Params)
	}
	out, err := codec.EncodeChat(req, codec.TierIdentity)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != string(src) {
		t.Fatalf("identity changed body: %s", out)
	}
}

func TestEncodeTranslateOmitsExtras(t *testing.T) {
	req := ir.Request{Protocol: "chat", Params: ir.ClientParams{Model: "m"}, Extras: ir.VendorExtras{"foo": json.RawMessage(`1`)}}
	out, err := codec.EncodeChat(req, codec.TierTranslate)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	_ = json.Unmarshal(out, &obj)
	if _, ok := obj["foo"]; ok {
		t.Fatalf("translate should drop extras: %v", obj)
	}
}
