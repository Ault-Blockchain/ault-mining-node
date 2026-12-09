package client

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	accountxtypes "github.com/Ault-Blockchain/ault/v2/x/accountx/types"
	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	authtx "github.com/cosmos/cosmos-sdk/x/auth/tx"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	cryptocodec "github.com/cosmos/evm/crypto/codec"
	"github.com/cosmos/evm/crypto/ethsecp256k1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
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
}

func (q *broadcastStub) BroadcastTx(_ context.Context, req *txtypes.BroadcastTxRequest, _ ...grpc.CallOption) (*txtypes.BroadcastTxResponse, error) {
	index := len(q.requests)
	q.requests = append(q.requests, append([]byte(nil), req.TxBytes...))
	if index >= len(q.responses) {
		return nil, errors.New("unexpected broadcast retry")
	}
	switch q.responses[index] {
	case "network error":
		return nil, errors.New("rpc unavailable")
	case "out of gas":
		return &txtypes.BroadcastTxResponse{TxResponse: &sdk.TxResponse{Code: 11, RawLog: "out of gas"}}, nil
	case "fee required":
		return &txtypes.BroadcastTxResponse{TxResponse: &sdk.TxResponse{Code: 13, RawLog: "insufficient fee"}}, nil
	default:
		return &txtypes.BroadcastTxResponse{TxResponse: &sdk.TxResponse{TxHash: "submitted-hash"}}, nil
	}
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
					tx, err := c.txConfig.TxDecoder()(bytes)
					require.NoError(t, err)
					feeTx := tx.(sdk.FeeTx)
					require.True(t, feeTx.GetFee().IsZero(), "signed fee must be zero")
					require.Equal(t, uint64(131_000), feeTx.GetGas())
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
		wantErr       string
	}{
		{name: "confirmed", txResponse: &txtypes.GetTxResponse{TxResponse: &sdk.TxResponse{}}},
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
