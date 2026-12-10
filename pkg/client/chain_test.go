package client

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeGRPCEndpoint(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		requireTLS bool
		endpoint   string
		useTLS     bool
		wantErr    bool
	}{
		{name: "plain host default port", raw: "node.example", endpoint: "node.example:9090"},
		{name: "plain host:443 infers TLS", raw: "node.example:443", endpoint: "node.example:443", useTLS: true},
		{name: "grpcs scheme", raw: "grpcs://node.example", endpoint: "node.example:443", useTLS: true},
		{name: "require TLS host default port", raw: "node.example", requireTLS: true, endpoint: "node.example:443", useTLS: true},
		{name: "require TLS host:9090", raw: "node.example:9090", requireTLS: true, endpoint: "node.example:9090", useTLS: true},
		{name: "require TLS https scheme", raw: "https://node.example", requireTLS: true, endpoint: "node.example:443", useTLS: true},
		{name: "require TLS rejects grpc scheme", raw: "grpc://node.example:9090", requireTLS: true, wantErr: true},
		{name: "require TLS rejects http scheme", raw: "http://node.example", requireTLS: true, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			endpoint, useTLS, serverName, err := normalizeGRPCEndpoint(tt.raw, tt.requireTLS)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.endpoint, endpoint)
			assert.Equal(t, tt.useTLS, useTLS)
			assert.Equal(t, "node.example", serverName)
		})
	}
}

func TestParseGRPCEndpointsRequireTLS(t *testing.T) {
	endpoints, err := parseGRPCEndpoints("a.example:9090, grpcs://b.example", true)
	require.NoError(t, err)
	for _, ep := range endpoints {
		assert.True(t, ep.useTLS, ep.endpoint)
	}

	_, err = parseGRPCEndpoints("a.example:9090, grpc://b.example:9090", true)
	require.Error(t, err)
}
