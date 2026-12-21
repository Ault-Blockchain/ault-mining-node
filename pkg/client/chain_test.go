package client

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"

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

func TestResolveSigner(t *testing.T) {
	key := sdk.AccAddress([]byte("signing_key_________"))
	operator := sdk.AccAddress([]byte("operator_address____"))
	for _, tc := range []struct {
		name         string
		operatorAddr string
		wantOperator sdk.AccAddress
		wantAgent    sdk.AccAddress
		wantErr      bool
	}{
		{name: "unset keeps operator key", wantOperator: key},
		{name: "own address keeps operator key", operatorAddr: key.String(), wantOperator: key},
		{name: "other operator uses mining agent", operatorAddr: operator.String(), wantOperator: operator, wantAgent: key},
		{name: "invalid address", operatorAddr: "not-an-address", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotOperator, gotAgent, err := resolveSigner(key, tc.operatorAddr)
			if tc.wantErr {
				require.ErrorContains(t, err, "MINER_OPERATOR_ADDRESS")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantOperator, gotOperator)
			assert.Equal(t, tc.wantAgent, gotAgent)
		})
	}
}

func TestAgentRejectionClassification(t *testing.T) {
	for _, tc := range []struct {
		raw                         string
		permanent, expired, replays bool
	}{
		{raw: "agent not found", permanent: true},
		{raw: "msg type *types.MsgSend is not allowed for agent tx: message type not allowed for agent tx", permanent: true},
		{raw: "AGENT_TYPE_UNSPECIFIED cannot sign msg type *types.MsgBatchSubmitWork: message type not allowed for agent tx", permanent: true},
		{raw: "master account is not opened for fee-free transactions: account not opened", permanent: true},
		{raw: "unordered tx ttl exceeds 5m0s: agent transaction is invalid", permanent: true},
		{raw: "block time: 2026-01-01 00:01:00 +0000 UTC, timeout timestamp: 2026-01-01 00:00:00 +0000 UTC: tx timeout", permanent: true, expired: true},
		{raw: "agent tx contains timeout_timestamp that has already passed: agent transaction is invalid", permanent: true, expired: true},
		{raw: "sender ault1xyz has already used timeout 1767225600000000000: unordered nonce already used (replay)", replays: true},
		{raw: "tx already exists in cache"},
		{raw: "rate limit exceeded"},
		{raw: "duplicate work submission"},
	} {
		assert.Equal(t, tc.permanent, isPermanentAgentRejection(tc.raw), tc.raw)
		assert.Equal(t, tc.expired, isAgentTxExpired(tc.raw), tc.raw)
		assert.Equal(t, tc.replays, isUnorderedNonceReplay(tc.raw), tc.raw)
	}
}
