package accounts

import (
	"errors"
	"strings"
	"testing"
)

func TestAPIKeySecretRoundTrip(t *testing.T) {
	secret := "sk_test_0123456789abcdef"
	master := "master-key-for-tests"
	payload, err := EncryptAPIKeySecret(secret, master)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(payload, apiKeySecretPrefix) || strings.Contains(payload, secret) {
		t.Fatalf("payload=%q", payload)
	}
	got, err := DecryptAPIKeySecret(payload, master)
	if err != nil {
		t.Fatal(err)
	}
	if got != secret {
		t.Fatalf("got=%q want=%q", got, secret)
	}

	other, err := EncryptAPIKeySecret(secret, master)
	if err != nil {
		t.Fatal(err)
	}
	if other == payload {
		t.Fatal("nonce must make each ciphertext unique")
	}
}

func TestAPIKeySecretRejectsWrongKeyAndTamper(t *testing.T) {
	payload, err := EncryptAPIKeySecret("sk_secret", "right")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecryptAPIKeySecret(payload, "wrong"); !errors.Is(err, ErrAPIKeySecretUnavailable) {
		t.Fatalf("wrong key err=%v", err)
	}
	tampered := payload[:len(payload)-1] + string(payload[len(payload)-1]^1)
	if _, err := DecryptAPIKeySecret(tampered, "right"); !errors.Is(err, ErrAPIKeySecretUnavailable) {
		t.Fatalf("tampered err=%v", err)
	}
	if _, err := DecryptAPIKeySecret("", "right"); !errors.Is(err, ErrAPIKeySecretUnavailable) {
		t.Fatalf("empty err=%v", err)
	}
}

func TestAPIKeySecretRequiresMasterAndSecret(t *testing.T) {
	if _, err := EncryptAPIKeySecret("", "master"); err == nil {
		t.Fatal("empty secret must fail")
	}
	if _, err := EncryptAPIKeySecret("sk_secret", ""); err == nil {
		t.Fatal("empty master must fail")
	}
}
