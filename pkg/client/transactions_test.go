package client

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	tmhash "github.com/cometbft/cometbft/crypto/tmhash"

	accountxtypes "github.com/Ault-Blockchain/ault/v2/x/accountx/types"
	agenttypes "github.com/Ault-Blockchain/ault/v2/x/agent/types"
	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	signingtypes "github.com/cosmos/cosmos-sdk/types/tx/signing"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	authtx "github.com/cosmos/cosmos-sdk/x/auth/tx"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	cryptocodec "github.com/cosmos/evm/crypto/codec"
	"github.com/cosmos/evm/crypto/ethsecp256k1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type accountxQueryStub struct {
	accountxtypes.QueryClient
	response *accountxtypes.QueryIsOpenedResponse
	err      error
	address  string
}

type forbiddenFeeEligibilityQuery struct {
	minertypes.QueryClient
	t *testing.T
}

func (q forbiddenFeeEligibilityQuery) Params(context.Context, *minertypes.QueryParamsRequest, ...grpc.CallOption) (*minertypes.QueryParamsResponse, error) {
	q.t.Fatal("fee-free signing must not depend on endpoint-reported fee eligibility")
	return nil, nil
}

type broadcastStub struct {
	txQueryStub
	responses []string
	requests  [][]byte
	// delivered makes GetTx report the first broadcast tx as delivered.
	delivered bool
}

func (q *broadcastStub) BroadcastTx(ctx context.Context, req *txtypes.BroadcastTxRequest, _ ...grpc.CallOption) (*txtypes.BroadcastTxResponse, error) {
	index := len(q.requests)
	q.requests = append(q.requests, append([]byte(nil), req.TxBytes...))
	if index >= len(q.responses) {
		return nil, errors.New("unexpected broadcast retry")
	}
	rejected := func(code uint32, raw string) (*txtypes.BroadcastTxResponse, error) {
		return &txtypes.BroadcastTxResponse{TxResponse: &sdk.TxResponse{Code: code, RawLog: raw}}, nil
	}
	switch q.responses[index] {
	case "network error":
		return nil, errors.New("rpc unavailable")
	case "broadcast timeout":
		<-ctx.Done()
		return nil, ctx.Err()
	case "out of gas":
		return rejected(11, "out of gas")
	case "fee required":
		return rejected(13, "insufficient fee")
	case "in cache":
		// The SDK maps CometBFT's ErrTxInCache to code 19 without a raw log.
		return &txtypes.BroadcastTxResponse{TxResponse: &sdk.TxResponse{Code: 19, Codespace: "sdk"}}, nil
	case "agent not found":
		return rejected(3, "agent not found")
	case "nonce used":
		return rejected(8, "sender ault1xyz has already used timeout 1: unordered nonce already used (replay)")
	case "expired":
		return rejected(42, "block time: 2026-01-01 00:01:00 +0000 UTC, timeout timestamp: 2026-01-01 00:00:00 +0000 UTC: tx timeout")
	default:
		return &txtypes.BroadcastTxResponse{TxResponse: &sdk.TxResponse{TxHash: "submitted-hash"}}, nil
	}
}

func (q *broadcastStub) GetTx(ctx context.Context, req *txtypes.GetTxRequest, opts ...grpc.CallOption) (*txtypes.GetTxResponse, error) {
	if q.delivered && len(q.requests) > 0 && req.Hash == fmt.Sprintf("%X", tmhash.Sum(q.requests[0])) {
		return &txtypes.GetTxResponse{TxResponse: &sdk.TxResponse{TxHash: req.Hash}}, nil
	}
	return q.txQueryStub.GetTx(ctx, req, opts...)
}

func TestBroadcastTransactionFeeFree(t *testing.T) {
	for _, tc := range []struct {
		name      string
		responses []string
		wantErr   string
	}{
		{name: "accepted", responses: []string{"accepted"}},
		{name: "out of gas stops immediately", responses: []string{"out of gas"}, wantErr: "out of gas"},
		{name: "network retry remains free", responses: []string{"network error", "accepted"}},
		{name: "no paid fallback", responses: []string{"fee required", "fee required", "fee required", "fee required"}, wantErr: "insufficient fee"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				registry := codectypes.NewInterfaceRegistry()
				minertypes.RegisterInterfaces(registry)
				authtypes.RegisterInterfaces(registry)
				cryptocodec.RegisterInterfaces(registry)
				cdc := codec.NewProtoCodec(registry)
				keyBytes := make([]byte, 32)
				keyBytes[31] = 1
				key := &ethsecp256k1.PrivKey{Key: keyBytes}
				address := sdk.AccAddress(key.PubKey().Address())
				account := authtypes.NewBaseAccountWithAddress(address)
				require.NoError(t, account.SetSequence(40))
				packed, err := codectypes.NewAnyWithValue(account)
				require.NoError(t, err)
				msg := &minertypes.MsgBatchSubmitWork{Submitter: address.String(), Submissions: make([]minertypes.WorkSubmission, 2)}
				rpc := &broadcastStub{responses: tc.responses}
				c := &ChainClient{
					address: address, privKey: key, chainID: "ault_10904-1",
					interfaceRegistry: registry, protoCodec: cdc, txConfig: authtx.NewTxConfig(cdc, authtx.DefaultSignModes),
					grpcEndpoints: []grpcEndpointConfig{{}},
					queryClient:   forbiddenFeeEligibilityQuery{t: t},
					authClient:    authQueryStub{response: &authtypes.QueryAccountResponse{Account: packed}},
					txClient:      rpc,
					seqInit:       true, nextSeq: 40, lastSeqSync: time.Now(),
					gasLimitsCache:   map[string]feeFreeGasLimit{sdk.MsgTypeURL(msg): {base: 76_000, perUnit: 27_500}},
					gasLimitsCacheAt: time.Now(),
				}
				hash, sequence, err := c.broadcastTransaction(context.Background(), address, msg)
				if tc.wantErr != "" {
					require.ErrorContains(t, err, tc.wantErr)
				} else {
					require.NoError(t, err)
					require.Equal(t, "submitted-hash", hash)
					require.Equal(t, uint64(40), sequence)
				}
				require.Len(t, rpc.requests, len(tc.responses))
				for _, bytes := range rpc.requests {
					decoded, err := c.txConfig.TxDecoder()(bytes)
					require.NoError(t, err)
					tx := decoded.(interface {
						sdk.FeeTx
						sdk.TxWithUnordered
						GetExtensionOptions() []*codectypes.Any
					})
					require.True(t, tx.GetFee().IsZero(), "signed fee must be zero")
					require.Equal(t, uint64(131_000), tx.GetGas())
					require.False(t, tx.GetUnordered(), "legacy txs are ordered")
					require.True(t, tx.GetTimeoutTimeStamp().IsZero())
					require.Empty(t, tx.GetExtensionOptions())
				}
			})
		})
	}
}

func TestBroadcastTransactionMiningAgent(t *testing.T) {
	for _, tc := range []struct {
		name      string
		responses []string
		endpoints int
		delivered bool
		// renewedAt lists the attempts that must sign a new timeout; every
		// other retry must resend the previous bytes unchanged.
		renewedAt []int
		wantHash  string
		wantErr   string
	}{
		{name: "network retry resends same tx", responses: []string{"network error", "accepted"}},
		{name: "broadcast timeout resends same tx", responses: []string{"broadcast timeout", "accepted"}},
		{name: "unconfirmed duplicate resends same tx", responses: []string{"in cache", "accepted"}},
		{name: "timeout renewed after expiry", responses: []string{"broadcast timeout", "broadcast timeout", "broadcast timeout", "accepted"}, renewedAt: []int{3}},
		{name: "resend rejected as expired renews timeout", responses: []string{"broadcast timeout", "broadcast timeout", "expired", "accepted"}, renewedAt: []int{3}},
		{name: "fresh tx rejected as expired stops", responses: []string{"expired"}, endpoints: 2, wantErr: "timeout timestamp"},
		{name: "agent not found stops without rotating", responses: []string{"agent not found"}, endpoints: 2, wantErr: "agent not found"},
		{name: "nonce replay waits for delivered copy", responses: []string{"nonce used"}, delivered: true},
		{name: "tx in cache waits for delivered copy", responses: []string{"in cache"}, delivered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				registry := codectypes.NewInterfaceRegistry()
				minertypes.RegisterInterfaces(registry)
				agenttypes.RegisterInterfaces(registry)
				authtypes.RegisterInterfaces(registry)
				cryptocodec.RegisterInterfaces(registry)
				cdc := codec.NewProtoCodec(registry)
				keyBytes := make([]byte, 32)
				keyBytes[31] = 2
				agentKey := &ethsecp256k1.PrivKey{Key: keyBytes}
				agentAddr := sdk.AccAddress(agentKey.PubKey().Address())
				operator := sdk.AccAddress([]byte("operator_address____"))
				account := authtypes.NewBaseAccount(operator, nil, 7, 40)
				packed, err := codectypes.NewAnyWithValue(account)
				require.NoError(t, err)
				msg := &minertypes.MsgBatchSubmitWork{Submitter: operator.String(), Submissions: make([]minertypes.WorkSubmission, 2)}
				rpc := &broadcastStub{responses: tc.responses, delivered: tc.delivered}
				endpoints := make([]grpcEndpointConfig, max(tc.endpoints, 1))
				for i := range endpoints {
					endpoints[i].endpoint = fmt.Sprintf("grpc-%d:9090", i)
				}
				c := &ChainClient{
					address: operator, agentAddress: agentAddr, privKey: agentKey, chainID: "ault_10904-1",
					interfaceRegistry: registry, protoCodec: cdc, txConfig: authtx.NewTxConfig(cdc, authtx.DefaultSignModes),
					grpcEndpoints:    endpoints,
					authClient:       authQueryStub{response: &authtypes.QueryAccountResponse{Account: packed}},
					txClient:         rpc,
					gasLimitsCache:   map[string]feeFreeGasLimit{sdk.MsgTypeURL(msg): {base: 76_000, perUnit: 27_500}},
					gasLimitsCacheAt: time.Now(),
				}

				start := time.Now()
				hash, sequence, err := c.broadcastTransaction(context.Background(), operator, msg)
				require.Len(t, rpc.requests, len(tc.responses))
				switch {
				case tc.wantErr != "":
					require.ErrorContains(t, err, tc.wantErr)
					require.Equal(t, "grpc-0:9090", c.grpcEndpoints[0].endpoint, "a permanent rejection must not rotate endpoints")
				case tc.delivered:
					require.NoError(t, err)
					require.Equal(t, fmt.Sprintf("%X", tmhash.Sum(rpc.requests[0])), hash)
				default:
					require.NoError(t, err)
					require.Equal(t, "submitted-hash", hash)
				}
				require.Zero(t, sequence)
				require.Equal(t, uint64(40), c.nextSeq, "agent txs must not advance the ordered sequence")

				var previous time.Time
				for i, bytes := range rpc.requests {
					decoded, err := c.txConfig.TxDecoder()(bytes)
					require.NoError(t, err)
					tx := decoded.(interface {
						authsigning.Tx
						sdk.TxWithUnordered
						GetExtensionOptions() []*codectypes.Any
					})
					timeout := tx.GetTimeoutTimeStamp()
					if i > 0 {
						if slices.Contains(tc.renewedAt, i) {
							require.True(t, timeout.After(previous.Add(agentTxTimeoutMargin)), "attempt %d must renew the timeout", i)
						} else {
							require.Equal(t, rpc.requests[i-1], bytes, "attempt %d must resend the same tx", i)
						}
					}
					previous = timeout

					require.Equal(t, []sdk.Msg{msg}, tx.GetMsgs())
					require.Len(t, tx.GetExtensionOptions(), 1)
					require.Equal(t, "/ault.agent.v1.ExtensionOptionsAgentTx", tx.GetExtensionOptions()[0].TypeUrl)
					require.True(t, tx.GetUnordered())
					require.WithinRange(t, timeout, start.Add(agentTxTimeout), time.Now().Add(agentTxTimeout))
					require.True(t, tx.GetFee().IsZero())
					require.Empty(t, tx.FeePayer())
					require.Empty(t, tx.FeeGranter())
					require.Equal(t, uint64(131_000), tx.GetGas())

					sigs, err := tx.GetSignaturesV2()
					require.NoError(t, err)
					require.Len(t, sigs, 1)
					require.Zero(t, sigs[0].Sequence)
					require.True(t, sigs[0].PubKey.Equals(agentKey.PubKey()))
					data := sigs[0].Data.(*signingtypes.SingleSignatureData)
					require.Equal(t, signingtypes.SignMode_SIGN_MODE_DIRECT, data.SignMode)
					// The chain verifies with the message account's (operator's) account number.
					signBytes, err := authsigning.GetSignBytesAdapter(context.Background(), c.txConfig.SignModeHandler(), signingtypes.SignMode_SIGN_MODE_DIRECT,
						authsigning.SignerData{ChainID: c.chainID, AccountNumber: 7, Sequence: 0, PubKey: agentKey.PubKey(), Address: agentAddr.String()}, tx)
					require.NoError(t, err)
					require.True(t, agentKey.PubKey().VerifySignature(signBytes, data.Signature))
				}
			})
		})
	}
}

func TestSubmitWorkFallbackGasWindows(t *testing.T) {
	c := &ChainClient{gasLimitsCache: map[string]feeFreeGasLimit{}, gasLimitsCacheAt: time.Now()}
	for _, network := range []struct {
		name                string
		base, perSubmission uint64
	}{
		{"v2.2.0", 72_000, 27_000},
		{"v3", 76_000, 27_500},
	} {
		t.Run(network.name, func(t *testing.T) {
			for count := uint64(1); count <= 500; count++ {
				minimum := network.base + network.perSubmission*count
				gas := c.feeFreeMinGasOrDefault(context.Background(), &minertypes.MsgBatchSubmitWork{}, count)
				require.GreaterOrEqual(t, gas, minimum, "batch size %d", count)
				require.LessOrEqual(t, gas, minimum*120/100, "batch size %d", count)
			}
		})
	}
}

func (q accountxQueryStub) IsOpened(_ context.Context, req *accountxtypes.QueryIsOpenedRequest, _ ...grpc.CallOption) (*accountxtypes.QueryIsOpenedResponse, error) {
	if req.Address != q.address {
		return nil, errors.New("queried the wrong operator address")
	}
	return q.response, q.err
}

type authQueryStub struct {
	authtypes.QueryClient
	response *authtypes.QueryAccountResponse
	err      error
}

func (q authQueryStub) Account(context.Context, *authtypes.QueryAccountRequest, ...grpc.CallOption) (*authtypes.QueryAccountResponse, error) {
	if q.response == nil && q.err == nil {
		return nil, errors.New("unexpected account query before open-account check")
	}
	return q.response, q.err
}

type txQueryStub struct {
	txtypes.ServiceClient
	response *txtypes.GetTxResponse
}

func (q txQueryStub) GetTx(_ context.Context, req *txtypes.GetTxRequest, _ ...grpc.CallOption) (*txtypes.GetTxResponse, error) {
	if req.Hash != "submitted-hash" {
		return nil, errors.New("queried the wrong transaction")
	}
	if q.response == nil {
		return nil, errors.New("transaction not indexed")
	}
	return q.response, nil
}

func TestWaitForTxConfirmationSequenceContention(t *testing.T) {
	for _, tc := range []struct {
		name          string
		chainSequence uint64
		txResponse    *txtypes.GetTxResponse
		accountErr    error
		agent         bool
		wantErr       string
	}{
		{name: "confirmed", txResponse: &txtypes.GetTxResponse{TxResponse: &sdk.TxResponse{}}},
		{name: "agent tx ignores operator sequence", chainSequence: 42, agent: true, wantErr: "transaction not confirmed"},
		{name: "execution failure", chainSequence: 42, txResponse: &txtypes.GetTxResponse{TxResponse: &sdk.TxResponse{Code: 18}}, wantErr: "transaction failed with code 18"},
		{name: "sequence advanced", chainSequence: 42, wantErr: "sequence mismatch"},
		{name: "sequence unchanged", chainSequence: 40, wantErr: "transaction not confirmed"},
		{name: "sequence behind", chainSequence: 39, wantErr: "transaction not confirmed"},
		{name: "account query unavailable", accountErr: errors.New("rpc unavailable"), wantErr: "transaction not confirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				address := sdk.AccAddress([]byte("operator_address____"))
				account := authtypes.NewBaseAccountWithAddress(address)
				require.NoError(t, account.SetSequence(tc.chainSequence))
				packed, err := codectypes.NewAnyWithValue(account)
				require.NoError(t, err)
				registry := codectypes.NewInterfaceRegistry()
				authtypes.RegisterInterfaces(registry)
				c := &ChainClient{
					address:           address,
					agentAddress:      agentAddressIf(tc.agent),
					nextSeq:           100, // A newer local broadcast must not change the sequence being checked.
					grpcEndpoints:     []grpcEndpointConfig{{}},
					interfaceRegistry: registry,
					authClient:        authQueryStub{response: &authtypes.QueryAccountResponse{Account: packed}, err: tc.accountErr},
					txClient:          txQueryStub{response: tc.txResponse},
				}
				err = c.waitForTxConfirmation(context.Background(), "submitted-hash", 40)
				if tc.wantErr != "" {
					require.ErrorContains(t, err, tc.wantErr)
					return
				}
				require.NoError(t, err)
			})
		})
	}
}

func TestSetOwnerVRFKeyRejectsUnopenedAccount(t *testing.T) {
	address := sdk.AccAddress([]byte("operator_address____"))
	c := &ChainClient{
		address:        address,
		grpcEndpoints:  []grpcEndpointConfig{{}},
		accountxClient: accountxQueryStub{address: address.String(), response: &accountxtypes.QueryIsOpenedResponse{}},
		authClient:     authQueryStub{},
	}
	err := c.SetOwnerVRFKey(context.Background(), make([]byte, 32), 0, false)
	require.ErrorContains(t, err, "account is not opened")
	require.ErrorContains(t, err, "aultd tx accountx open-account "+address.String())
}

func agentAddressIf(agent bool) sdk.AccAddress {
	if !agent {
		return nil
	}
	return sdk.AccAddress([]byte("mining_agent________"))
}

func TestSetOwnerVRFKeyRejectsMiningAgent(t *testing.T) {
	c := &ChainClient{
		address:      sdk.AccAddress([]byte("operator_address____")),
		agentAddress: agentAddressIf(true),
		chainID:      "ault_10904-1",
	}
	err := c.SetOwnerVRFKey(context.Background(), make([]byte, 32), 0, true)
	require.ErrorContains(t, err, "mining agent cannot register VRF keys")
	require.ErrorContains(t, err, "aultd tx miner set-owner-vrf-key")
}

type agentQueryStub struct {
	agenttypes.QueryClient
	response *agenttypes.QueryAgentResponse
	err      error
	requests []*agenttypes.QueryAgentRequest
}

func (q *agentQueryStub) Agent(_ context.Context, req *agenttypes.QueryAgentRequest, _ ...grpc.CallOption) (*agenttypes.QueryAgentResponse, error) {
	q.requests = append(q.requests, req)
	return q.response, q.err
}

type minerRoleQueryStub struct {
	minertypes.QueryClient
	owner    string
	vrfKey   []byte
	operator bool
}

func (q minerRoleQueryStub) OwnerKey(_ context.Context, req *minertypes.QueryOwnerKeyRequest, _ ...grpc.CallOption) (*minertypes.QueryOwnerKeyResponse, error) {
	if req.Owner != q.owner {
		return nil, errors.New("queried the wrong address")
	}
	return &minertypes.QueryOwnerKeyResponse{VrfPubkey: q.vrfKey}, nil
}

func (q minerRoleQueryStub) OperatorInfo(_ context.Context, req *minertypes.QueryOperatorInfoRequest, _ ...grpc.CallOption) (*minertypes.QueryOperatorInfoResponse, error) {
	if req.Operator != q.owner {
		return nil, errors.New("queried the wrong address")
	}
	if !q.operator {
		return nil, status.Error(codes.NotFound, "operator not found")
	}
	return &minertypes.QueryOperatorInfoResponse{}, nil
}

func TestEnsureMiningAgent(t *testing.T) {
	operator := sdk.AccAddress([]byte("operator_address____"))
	agentKey := &ethsecp256k1.PrivKey{Key: append(make([]byte, 31), 3)}
	agent := sdk.AccAddress(agentKey.PubKey().Address())
	notFound := status.Error(codes.NotFound, "agent not found")
	for _, tc := range []struct {
		name         string
		agent        sdk.AccAddress
		response     *agenttypes.QueryAgentResponse
		err          error
		agentVRFKey  []byte
		agentIsMiner bool
		wantErr      string
	}{
		{name: "operator key skips query"},
		{name: "approved", agent: agent, response: &agenttypes.QueryAgentResponse{Agent: &agenttypes.Agent{}}},
		{name: "not approved", agent: agent, err: notFound, wantErr: "aultd tx agent approve " + hex.EncodeToString(agentKey.PubKey().Bytes()) + " --mining"},
		{name: "not approved key has VRF key", agent: agent, err: notFound, agentVRFKey: make([]byte, 32), wantErr: "has a VRF key, so the chain will not approve it as a mining agent"},
		{name: "not approved key is operator", agent: agent, err: notFound, agentIsMiner: true, wantErr: "is a registered operator, so the chain will not approve it as a mining agent"},
		{name: "query failure", agent: agent, err: errors.New("rpc unavailable"), wantErr: "rpc unavailable"},
		{name: "empty response", agent: agent, response: &agenttypes.QueryAgentResponse{}, wantErr: "empty mining agent response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				query := &agentQueryStub{response: tc.response, err: tc.err}
				c := &ChainClient{
					address: operator, agentAddress: tc.agent, privKey: agentKey, chainID: "ault_10904-1",
					grpcEndpoints: []grpcEndpointConfig{{}},
					agentClient:   query,
					queryClient:   minerRoleQueryStub{owner: agent.String(), vrfKey: tc.agentVRFKey, operator: tc.agentIsMiner},
				}
				err := c.EnsureMiningAgent(context.Background())
				if tc.wantErr != "" {
					require.ErrorContains(t, err, tc.wantErr)
				} else {
					require.NoError(t, err)
				}
				if tc.agent == nil {
					require.Empty(t, query.requests)
					return
				}
				require.Equal(t, operator.String(), query.requests[0].MasterAddress)
				require.Equal(t, agent.String(), query.requests[0].AgentAddress)
				if tc.err == notFound {
					require.Len(t, query.requests, 1, "NotFound must not be retried")
				}
			})
		})
	}
}

func TestEnsureAccountOpened(t *testing.T) {
	address := sdk.AccAddress([]byte("operator_address____"))
	for _, tc := range []struct {
		name     string
		response *accountxtypes.QueryIsOpenedResponse
		err      error
		wantErr  string
	}{
		{name: "opened", response: &accountxtypes.QueryIsOpenedResponse{Opened: true}},
		{name: "unopened", response: &accountxtypes.QueryIsOpenedResponse{}, wantErr: "account is not opened"},
		{name: "empty response", wantErr: "empty operator account"},
		{name: "query failure", err: errors.New("rpc unavailable"), wantErr: "rpc unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &ChainClient{
				address:        address,
				chainID:        "ault_10904-1",
				grpcEndpoints:  []grpcEndpointConfig{{}},
				accountxClient: accountxQueryStub{address: address.String(), response: tc.response, err: tc.err},
			}
			err := c.EnsureAccountOpened(context.Background())
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}
