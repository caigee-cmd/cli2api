package policy_test

import (
	"net"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/policy"
)

func TestPublicIPPolicyTable(t *testing.T) {
	allowed := []string{"1.1.1.1", "8.8.8.8", "93.184.216.34", "2606:4700:4700::1111"}
	for _, raw := range allowed {
		if !policy.IsPublicIP(net.ParseIP(raw)) {
			t.Errorf("IsPublicIP(%s) = false", raw)
		}
	}
	blocked := []string{
		"0.0.0.0", "10.0.0.1", "100.64.0.1", "127.0.0.1", "169.254.169.254",
		"172.16.0.1", "192.168.1.1", "192.0.0.1", "192.0.2.1", "198.18.0.1",
		"198.51.100.1", "203.0.113.1", "224.0.0.1", "255.255.255.255",
		"::1", "fd00::1", "fe80::1", "ff02::1", "2001:db8::1",
	}
	for _, raw := range blocked {
		if policy.IsPublicIP(net.ParseIP(raw)) {
			t.Errorf("IsPublicIP(%s) = true", raw)
		}
	}
	if policy.IsPublicIP(nil) {
		t.Fatal("nil IP must not be public")
	}
}

func TestHostPolicyTable(t *testing.T) {
	for _, host := range []string{"localhost", "api.localhost", "metadata.google.internal", "169.254.169.254", "10.0.0.1", "100.64.0.1"} {
		if err := policy.ValidatePublicHost(host, "test endpoint"); err == nil {
			t.Errorf("ValidatePublicHost(%q) accepted", host)
		}
	}
	for _, host := range []string{"api.example.com", "8.8.8.8", "2606:4700:4700::1111"} {
		if err := policy.ValidatePublicHost(host, "test endpoint"); err != nil {
			t.Errorf("ValidatePublicHost(%q): %v", host, err)
		}
	}

	for _, host := range []string{"localhost", "api.localhost", "127.0.0.1", "192.168.1.10", "10.0.0.1"} {
		if err := policy.ValidateLANHost(host, "test endpoint"); err != nil {
			t.Errorf("ValidateLANHost(%q): %v", host, err)
		}
	}
	for _, host := range []string{"", "metadata.google.internal", "169.254.169.254", "fe80::1", "0.0.0.0"} {
		if err := policy.ValidateLANHost(host, "test endpoint"); err == nil {
			t.Errorf("ValidateLANHost(%q) accepted", host)
		}
	}
}

func TestHostPolicyErrorsNameSubject(t *testing.T) {
	err := policy.ValidatePublicHost("10.0.0.1", "zhipu base_url")
	if err == nil || !strings.Contains(err.Error(), "zhipu base_url") {
		t.Fatalf("error = %v", err)
	}
}

func TestSharedHTTPPolicyValues(t *testing.T) {
	if policy.GatewayMaxBodyBytes != 64<<20 {
		t.Fatalf("body cap = %d", policy.GatewayMaxBodyBytes)
	}
	if policy.GatewayCORSAllowOrigin != "*" || policy.GatewayCORSAllowMethods == "" {
		t.Fatal("CORS policy is empty")
	}
	for _, directive := range []string{"default-src", "script-src", "object-src", "frame-ancestors"} {
		if !strings.Contains(policy.UIContentSecurityPolicy, directive) {
			t.Errorf("CSP missing %s: %s", directive, policy.UIContentSecurityPolicy)
		}
	}
}
