package safeurl

import (
	"net/netip"
	"testing"
)

func TestValidateEndpoint_BlocksPrivateAndMetadata(t *testing.T) {
	t.Setenv(AllowLoopbackEnv, "")
	t.Setenv(AllowedPrivateHostsEnv, "")

	blocked := []string{
		"http://169.254.169.254/latest/meta-data/",
		"https://169.254.169.254/latest/meta-data/",
		"https://[::ffff:169.254.169.254]/latest/",
		"https://[64:ff9b::169.254.169.254]/latest/",
		"https://[64:ff9b::7f00:1]/v1",
		"https://127.0.0.1:8080/v1",
		"https://localhost/v1",
		"https://10.0.0.5/v1",
		"https://172.16.4.2/v1",
		"https://192.168.1.10/v1",
		"https://100.100.100.200/latest/meta-data/",
		"https://metadata.google.internal/computeMetadata/v1/",
		"https://service.internal/v1",
		"file:///etc/passwd",
		"https://user:pass@api.openai.com/v1",
	}
	for _, raw := range blocked {
		if err := ValidateEndpoint(raw, false); err == nil {
			t.Errorf("expected %q to be blocked", raw)
		}
	}

	if err := ValidateEndpoint("http://api.openai.com/v1", true); err == nil {
		t.Error("expected http:// to be rejected when requireHTTPS=true")
	}
	if err := ValidateEndpoint("https://api.openai.com/v1", true); err != nil {
		t.Errorf("expected public https endpoint to pass, got %v", err)
	}
}

func TestValidateEndpoint_HonoursExplicitPrivateAllowlist(t *testing.T) {
	t.Setenv(AllowLoopbackEnv, "")
	t.Setenv(AllowedPrivateHostsEnv, "vllm.internal,10.42.0.0/16")

	if err := ValidateEndpoint("http://vllm.internal:8000/v1", true); err != nil {
		t.Fatalf("expected allowlisted internal host to pass: %v", err)
	}
	if err := ValidateEndpoint("http://10.42.1.9:8000/v1", false); err != nil {
		t.Fatalf("expected allowlisted CIDR to pass: %v", err)
	}
	if err := ValidateEndpoint("http://10.99.1.9:8000/v1", false); err == nil {
		t.Fatal("expected non-allowlisted RFC1918 IP to remain blocked")
	}
	if !IsBlockedAddr(netip.MustParseAddr("64:ff9b::a63:109")) {
		t.Fatal("expected NAT64 non-allowlisted RFC1918 to be blocked")
	}
}

func TestSameEndpointOrigin(t *testing.T) {
	if !SameEndpointOrigin("https://api.openai.com/v1", "https://api.openai.com/v2/models") {
		t.Fatal("same host + https should match")
	}
	if SameEndpointOrigin("https://api.openai.com/v1", "https://evil.example.com/v1") {
		t.Fatal("different host must not match")
	}
	if SameEndpointOrigin("https://api.openai.com/v1", "http://api.openai.com/v1") {
		t.Fatal("https to http downgrade must not match")
	}
	if SameEndpointOrigin("", "https://evil.example.com/v1") {
		t.Fatal("empty to custom host must not match")
	}
}
