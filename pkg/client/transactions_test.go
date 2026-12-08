package client

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	accountxtypes "github.com/Ault-Blockchain/ault/v2/x/accountx/types"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

type accountxQueryStub struct {
	accountxtypes.QueryClient
	response *accountxtypes.QueryIsOpenedResponse
	err      error
	address  string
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
