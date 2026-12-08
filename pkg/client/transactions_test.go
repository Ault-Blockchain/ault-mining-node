package client

import (
	"context"
	"errors"
	"testing"

	accountxtypes "github.com/Ault-Blockchain/ault/v2/x/accountx/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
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

type authQueryStub struct{ authtypes.QueryClient }

func (authQueryStub) Account(context.Context, *authtypes.QueryAccountRequest, ...grpc.CallOption) (*authtypes.QueryAccountResponse, error) {
	return nil, errors.New("unexpected account query before open-account check")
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
