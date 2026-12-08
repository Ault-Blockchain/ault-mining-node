package client

import "testing"

func TestNormalizeGRPCEndpointRequireTLS(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		requireTLS bool
		wantEP     string
		wantTLS    bool
		wantErr    bool
	}{
		{"plain host default port", "node.example", false, "node.example:9090", false, false},
		{"plain host:443 infers TLS", "node.example:443", false, "node.example:443", true, false},
		{"grpcs scheme", "grpcs://node.example", false, "node.example:443", true, false},
		{"require TLS host default port", "node.example", true, "node.example:443", true, false},
		{"require TLS host:9090", "node.example:9090", true, "node.example:9090", true, false},
		{"require TLS grpcs scheme", "grpcs://node.example:9443", true, "node.example:9443", true, false},
		{"require TLS rejects grpc scheme", "grpc://node.example:9090", true, "", false, true},
		{"require TLS rejects http scheme", "http://node.example", true, "", false, true},
		{"require TLS https scheme", "https://node.example", true, "node.example:443", true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ep, useTLS, serverName, err := normalizeGRPCEndpoint(tc.raw, tc.requireTLS)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %s tls=%v", ep, useTLS)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if ep != tc.wantEP || useTLS != tc.wantTLS || serverName != "node.example" {
				t.Fatalf("got (%s, tls=%v, sni=%s), want (%s, tls=%v, sni=node.example)", ep, useTLS, serverName, tc.wantEP, tc.wantTLS)
			}
		})
	}
}

func TestParseGRPCEndpointsRequireTLSRejectsMixedList(t *testing.T) {
	if _, err := parseGRPCEndpoints("a.example:9090, grpc://b.example:9090", true); err == nil {
		t.Fatal("expected error for plaintext scheme in list when TLS is required")
	}
	eps, err := parseGRPCEndpoints("a.example:9090, grpcs://b.example", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, ep := range eps {
		if !ep.useTLS {
			t.Fatalf("endpoint %s not using TLS", ep.endpoint)
		}
	}
}
