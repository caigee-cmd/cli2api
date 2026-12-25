package providers

import (
	"bytes"
	"testing"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestNormalizeJSONBodyKeepsUTF8AndStripsBOM(t *testing.T) {
	raw := []byte(`{"code":"GROUP_CLOSED","message":"分组未开启"}`)
	if got := NormalizeJSONBody(raw); !bytes.Equal(got, raw) {
		t.Fatalf("valid UTF-8 changed: %q", got)
	}
	withBOM := append([]byte{0xef, 0xbb, 0xbf}, raw...)
	if got := NormalizeJSONBody(withBOM); !bytes.Equal(got, raw) {
		t.Fatalf("UTF-8 BOM not stripped: %q", got)
	}
}

func TestNormalizeJSONBodyDecodesGB18030(t *testing.T) {
	text := `{"code":"GROUP_CLOSED","message":"API Key 所属分组未到开启时间"}`
	encoded, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	got := NormalizeJSONBody(encoded)
	if !utf8.Valid(got) || string(got) != text {
		t.Fatalf("decoded = %q, want %q", got, text)
	}
}

func TestNormalizeJSONBodyReturnsUndecodableBytes(t *testing.T) {
	raw := []byte{0xff, 0xfe, 0x00, 0x01, 0x02}
	got := NormalizeJSONBody(raw)
	if !bytes.Equal(got, raw) {
		t.Fatalf("undecodable body changed: %x", got)
	}
}
