package workbuddy

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestOAuthBearerHeaders(t *testing.T) {
	header := http.Header{}
	SetChatHeaders(header, Credential{AccessToken: "oauth-token", UID: "uin-1", EnterpriseID: "ent-9", Domain: DomainCN}, "conv")
	if header.Get("X-Auth-Method") != "bearer" {
		t.Fatalf("method=%q", header.Get("X-Auth-Method"))
	}
	raw, err := base64.StdEncoding.DecodeString(header.Get("X-Userinfo"))
	if err != nil {
		t.Fatal(err)
	}
	var info map[string]string
	if err := json.Unmarshal(raw, &info); err != nil {
		t.Fatal(err)
	}
	if info["uin"] != "uin-1" || info["owner_uin"] != "ent-9" || info["token_source"] != "bearer" {
		t.Fatalf("userinfo=%v", info)
	}

	apiKey := http.Header{}
	SetChatHeaders(apiKey, Credential{AccessToken: "ck_live", UID: "uin-1", Domain: DomainCN}, "conv")
	if apiKey.Get("X-Auth-Method") != "api_key" || apiKey.Get("X-Userinfo") != "" {
		t.Fatalf("api key headers method=%q userinfo=%q", apiKey.Get("X-Auth-Method"), apiKey.Get("X-Userinfo"))
	}
}

func TestDeviceTokenFileWins(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "device-token.txt")
	if err := os.WriteFile(path, []byte("file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(deviceTokenFileEnv, path)
	header := http.Header{}
	SetChatHeaders(header, Credential{AccessToken: "oauth-token", UID: "uin-1", Domain: DomainCN, DeviceToken: "account-token"}, "conv")
	if header.Get("X-Device-Token") != "file-token" {
		t.Fatalf("token=%q", header.Get("X-Device-Token"))
	}

	if err := os.WriteFile(path, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := http.Header{}
	SetChatHeaders(empty, Credential{AccessToken: "oauth-token", UID: "uin-1", Domain: DomainCN, DeviceToken: "account-token"}, "conv")
	if empty.Get("X-Device-Token") != "account-token" {
		t.Fatalf("fallback=%q", empty.Get("X-Device-Token"))
	}

	huge := http.Header{}
	SetChatHeaders(huge, Credential{AccessToken: "oauth-token", UID: "uin-1", Domain: DomainCN, DeviceToken: string(make([]byte, 128*1024+1))}, "conv")
	if huge.Get("X-Device-Token") != "" {
		t.Fatal("oversized account token must be omitted")
	}
}

func TestDecodeCredentialKeepsDeviceToken(t *testing.T) {
	credential, err := DecodeCredential([]byte(`{"access_token":"at","uid":"u","device_token":"v3:abc"}`))
	if err != nil {
		t.Fatal(err)
	}
	if credential.DeviceToken != "v3:abc" {
		t.Fatalf("token=%q", credential.DeviceToken)
	}
}
