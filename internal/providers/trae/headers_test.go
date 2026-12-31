package trae

import (
	"net/http"
	"testing"
)

// The UG checkin backend keys its per-device daily limit on X-Device-Id.
// Numeric IDs issued by current logins must remain bare; legacy hex IDs use
// the aha-<hex> shape. Adding aha- to a numeric ID is itself rejected with 9074.
func TestSetUgHeadersNormalizesDeviceID(t *testing.T) {
	cases := []struct {
		name     string
		deviceID string
		want     string
	}{
		{"bare hex gets the aha prefix", "3ee0250fe3e0e6e03cdd8054e3a01a7b", "aha-3ee0250fe3e0e6e03cdd8054e3a01a7b"},
		{"prefixed id is left alone", "aha-3ee0250fe3e0e6e03cdd8054e3a01a7b", "aha-3ee0250fe3e0e6e03cdd8054e3a01a7b"},
		{"whitespace is trimmed", "  cfac6e546e2386ec29e13335393d79dc \n", "aha-cfac6e546e2386ec29e13335393d79dc"},
		{"numeric id is sent bare", "2848185088739722", "2848185088739722"},
		{"numeric aha prefix is preserved", "aha-2848185088739722", "aha-2848185088739722"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			header := http.Header{}
			SetUgHeaders(header, Credential{AccessToken: "at", DeviceID: testCase.deviceID})
			if got := header.Get("X-Device-Id"); got != testCase.want {
				t.Fatalf("X-Device-Id=%q want %q", got, testCase.want)
			}
			if got := header.Get("Authorization"); got != "Cloud-IDE-JWT at" {
				t.Fatalf("Authorization=%q", got)
			}
		})
	}

	header := http.Header{}
	SetUgHeaders(header, Credential{AccessToken: "at"})
	if got := header.Get("X-Device-Id"); got != "" {
		t.Fatalf("missing device id must not be sent: %q", got)
	}
}

func TestCNChatDeviceNormalizesHeaders(t *testing.T) {
	header := http.Header{}
	SetChatHeaders(header, Credential{UID: "u1", DeviceID: "1234567890123456", MachineID: "abc"})
	if got := header.Get("X-Device-Id"); len(got) != 15 || !isAllDigits(got) {
		t.Fatalf("device=%q", got)
	}
	if got := header.Get("X-Machine-Id"); len(got) != 64 {
		t.Fatalf("machine=%q", got)
	}
	again := http.Header{}
	SetChatHeaders(again, Credential{UID: "u1", DeviceID: "1234567890123456", MachineID: "abc"})
	if again.Get("X-Device-Id") != header.Get("X-Device-Id") || again.Get("X-Machine-Id") != header.Get("X-Machine-Id") {
		t.Fatal("normalized device headers must be stable")
	}

	kept := http.Header{}
	SetChatHeaders(kept, Credential{
		DeviceID:  "123456789012345",
		MachineID: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	})
	if kept.Get("X-Device-Id") != "123456789012345" {
		t.Fatalf("15-digit id rewritten: %s", kept.Get("X-Device-Id"))
	}
	if kept.Get("X-Machine-Id") != "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" {
		t.Fatalf("64-hex machine rewritten: %s", kept.Get("X-Machine-Id"))
	}
}

// The device public key belongs only in DeviceInfo.DevicePublicKey on the
// login/exchange JSON body. A PEM header value contains newlines, which
// net/http rejects with "invalid header field value", so chat/catalog headers
// must never carry the public key.
func TestChatHeadersOmitPublicKeyHeader(t *testing.T) {
	priv, pub, err := generateDeviceKey()
	if err != nil {
		t.Fatal(err)
	}
	for name, credential := range map[string]Credential{
		"private key only": {DevicePrivateKey: priv},
		"stored public key": {DevicePublicKey: pub},
	} {
		header := http.Header{}
		SetChatHeaders(header, credential)
		if got := header.Get("X-Device-Public-Key"); got != "" {
			t.Fatalf("%s: X-Device-Public-Key must not be sent: %q", name, got)
		}
		for key, values := range header {
			for _, value := range values {
				for _, r := range value {
					if r == '\n' || r == '\r' {
						t.Fatalf("%s: header %s contains a newline: %q", name, key, value)
					}
				}
			}
		}
	}
}
