package qoder

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestEncodeBodyRoundTrip(t *testing.T) {
	plain := []byte(`{"hello":"qoder","n":1}`) // length forces base64 padding
	encoded := EncodeBody(plain)
	if strings.Contains(encoded, "A") && strings.Contains(encoded, "B") && encoded == base64.StdEncoding.EncodeToString(plain) {
		t.Fatal("encoded body must not be standard base64")
	}
	if strings.Contains(encoded, "=") || !strings.Contains(encoded, "$") {
		t.Fatalf("padding must use $ not =: %s", encoded)
	}
	got, err := DecodeBody(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(plain) {
		t.Fatalf("round trip = %q", got)
	}
}

// encodeBodyReference is the pre-LUT implementation: per-byte IndexByte over
// the standard alphabet. Kept in the test so the lookup table is proven to
// produce byte-identical output, including padding and non-alphabet bytes.
func encodeBodyReference(plain []byte) string {
	std := base64.StdEncoding.EncodeToString(plain)
	n := len(std)
	a := n / 3
	rearranged := std[n-a:] + std[a:n-a] + std[:a]
	var b strings.Builder
	b.Grow(len(rearranged))
	for i := 0; i < len(rearranged); i++ {
		c := rearranged[i]
		if c == '=' {
			b.WriteByte('$')
			continue
		}
		if idx := strings.IndexByte(cosyStdAlphabet, c); idx >= 0 {
			b.WriteByte(cosyCustomAlphabet[idx])
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func TestEncodeBodyLookupTableMatchesReference(t *testing.T) {
	// Cover every base64 padding case (len%3 == 0,1,2) and a large body so the
	// three-way rearrangement is exercised at more than one split point.
	for size := 0; size <= 300; size++ {
		plain := make([]byte, size)
		for i := range plain {
			plain[i] = byte(i * 7)
		}
		if got, want := EncodeBody(plain), encodeBodyReference(plain); got != want {
			t.Fatalf("size=%d lut=%q reference=%q", size, got, want)
		}
		if size > 0 {
			decoded, err := DecodeBody(EncodeBody(plain))
			if err != nil || string(decoded) != string(plain) {
				t.Fatalf("size=%d round trip err=%v got=%d bytes", size, err, len(decoded))
			}
		}
	}
	large := make([]byte, 64<<10)
	for i := range large {
		large[i] = byte(i)
	}
	if EncodeBody(large) != encodeBodyReference(large) {
		t.Fatal("64KiB body must match the reference encoding")
	}
}

func BenchmarkEncodeBodyLookupTable(b *testing.B) {
	plain := bytes.Repeat([]byte(`{"messages":[{"role":"user","content":"hello qoder"}]}`), 400)
	b.SetBytes(int64(len(plain)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = EncodeBody(plain)
	}
}

func BenchmarkEncodeBodyReference(b *testing.B) {
	plain := bytes.Repeat([]byte(`{"messages":[{"role":"user","content":"hello qoder"}]}`), 400)
	b.SetBytes(int64(len(plain)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = encodeBodyReference(plain)
	}
}

func TestDecryptCLIUserPlainAndCipher(t *testing.T) {
	plain := []byte(`{"uid":"u-1","name":"Ada","access_token":"dt-token","refresh_token":"drt-token"}`)
	user, err := DecryptCLIUser(plain, "machine-id-is-long-enough")
	if err != nil {
		t.Fatal(err)
	}
	if user.uid() != "u-1" || user.token() != "dt-token" {
		t.Fatalf("plain user = %+v", user)
	}

	machineID := "0123456789abcdef-rest"
	encrypted, err := aesCBCEncrypt(plain, []byte(machineID[:16]), []byte(machineID[:16]))
	if err != nil {
		t.Fatal(err)
	}
	blob := []byte(base64.StdEncoding.EncodeToString(encrypted))
	user, err = DecryptCLIUser(blob, machineID)
	if err != nil {
		t.Fatal(err)
	}
	if user.Name != "Ada" || user.RefreshToken != "drt-token" {
		t.Fatalf("cipher user = %+v", user)
	}
	if _, err := DecryptCLIUser(blob, "short"); err == nil {
		t.Fatal("short machine id must fail")
	}
}

func TestSessionSignIsStableForMachineAndCoversBody(t *testing.T) {
	user := CLIUser{UID: "uid-9", Name: "Ada", AccessToken: "dt-1", RefreshToken: "drt-1"}
	a, err := NewSession(user)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewSession(user)
	if err != nil {
		t.Fatal(err)
	}
	if a.MachineID != b.MachineID || a.MachineToken != b.MachineToken || a.MachineType != b.MachineType {
		t.Fatalf("machine drift a=%+v b=%+v", a, b)
	}
	if a.MachineID == "" || len(a.MachineType) != 18 || len(a.MachineToken) != 43 {
		t.Fatalf("machine shape id=%q type=%q token=%q", a.MachineID, a.MachineType, a.MachineToken)
	}
	endpoint := ChatEndpoint("global")
	left, err := a.Sign("body-one", endpoint, time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	right, err := a.Sign("body-two", endpoint, time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if left["Authorization"] == right["Authorization"] {
		t.Fatal("signature must cover the body")
	}
	if !strings.HasPrefix(left["Authorization"], "Bearer COSY.") {
		t.Fatalf("authorization = %q", left["Authorization"])
	}
	if left["Cosy-Version"] != COSYVersion || left["Cosy-User"] != "uid-9" {
		t.Fatalf("headers = %#v", left)
	}
	if !strings.Contains(endpoint, "api2.qoder.sh") || !strings.Contains(ChatEndpoint("cn"), "gateway.qoder.com.cn") {
		t.Fatalf("endpoints global=%s cn=%s", endpoint, ChatEndpoint("cn"))
	}
}

func TestAESBlockRoundTripUsesMachineKey(t *testing.T) {
	key := []byte("0123456789abcdef")
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte("hello qoder user")
	enc, err := aesCBCEncrypt(plain, key, key)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]byte, len(enc))
	cipher.NewCBCDecrypter(block, key).CryptBlocks(out, enc)
	got, err := pkcs7Unpad(out, block.BlockSize())
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(plain) {
		t.Fatalf("got %q", got)
	}
}
