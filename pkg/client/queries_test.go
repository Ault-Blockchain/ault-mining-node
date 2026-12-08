package client

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	licensetypes "github.com/Ault-Blockchain/ault/v2/x/license/types"
	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

type ownedLicensesQueryStub struct {
	licensetypes.QueryClient
	owned []uint64
	err   error
}

func (q ownedLicensesQueryStub) BalanceOf(_ context.Context, req *licensetypes.QueryBalanceRequest, _ ...grpc.CallOption) (*licensetypes.QueryBalanceResponse, error) {
	if req.Owner != "miner" {
		return nil, errors.New("unexpected owner")
	}
	return &licensetypes.QueryBalanceResponse{Balance: uint64(len(q.owned))}, q.err
}

func (q ownedLicensesQueryStub) TokenOfOwnerByIndex(_ context.Context, req *licensetypes.QueryTokenByOwnerIndexRequest, _ ...grpc.CallOption) (*licensetypes.QueryTokenByOwnerIndexResponse, error) {
	if req.Owner != "miner" || req.Index >= uint64(len(q.owned)) {
		return nil, errors.New("unexpected owner or index")
	}
	return &licensetypes.QueryTokenByOwnerIndexResponse{Id: q.owned[req.Index]}, nil
}

type miningLicensesQueryStub struct {
	minertypes.QueryClient
	delegated       []uint64
	delegatedErr    error
	delegations     map[uint64]*minertypes.QueryLicenseDelegationResponse
	delegationError error
}

func (q miningLicensesQueryStub) DelegatedLicenses(_ context.Context, req *minertypes.QueryDelegatedLicensesRequest, _ ...grpc.CallOption) (*minertypes.QueryDelegatedLicensesResponse, error) {
	if req.Operator != "miner" {
		return nil, errors.New("unexpected operator")
	}
	return &minertypes.QueryDelegatedLicensesResponse{LicenseIds: q.delegated}, q.delegatedErr
}

func (q miningLicensesQueryStub) LicenseDelegation(_ context.Context, req *minertypes.QueryLicenseDelegationRequest, _ ...grpc.CallOption) (*minertypes.QueryLicenseDelegationResponse, error) {
	if response, ok := q.delegations[req.LicenseId]; ok {
		return response, q.delegationError
	}
	return &minertypes.QueryLicenseDelegationResponse{}, q.delegationError
}

func TestGetMiningLicenses(t *testing.T) {
	for _, tc := range []struct {
		name             string
		selfMining       bool
		owned, delegated []uint64
		delegations      map[uint64]*minertypes.QueryLicenseDelegationResponse
		ownedErr         error
		delegatedErr     error
		delegationErr    error
		want             []uint64
		wantErr          string
	}{
		{name: "self mining", selfMining: true, owned: []uint64{1, 2}, want: []uint64{1, 2}},
		{name: "operator mining", delegated: []uint64{3}, want: []uint64{3}},
		{name: "self mining excludes delegated licenses", selfMining: true, owned: []uint64{1, 2}, delegated: []uint64{3}, want: []uint64{1, 2}},
		{name: "operator mining excludes owned licenses", owned: []uint64{1, 2}, delegated: []uint64{3}, want: []uint64{3}},
		{name: "duplicate owned IDs", selfMining: true, owned: []uint64{1, 1, 2}, want: []uint64{1, 2}},
		{name: "owned license delegated away", selfMining: true, owned: []uint64{1, 2}, delegations: map[uint64]*minertypes.QueryLicenseDelegationResponse{
			2: {IsDelegated: true, Delegation: &minertypes.MiningDelegation{LicenseId: 2, Operator: "other-operator"}},
		}, want: []uint64{1}},
		{name: "no owned licenses", selfMining: true},
		{name: "no delegated licenses"},
		{name: "operator mining ignores ownership query failure", delegated: []uint64{3}, ownedErr: errors.New("ownership unavailable"), want: []uint64{3}},
		{name: "self mining ignores delegated query failure", selfMining: true, owned: []uint64{1}, delegatedErr: errors.New("delegations unavailable"), want: []uint64{1}},
		{name: "owned query failure", selfMining: true, ownedErr: errors.New("ownership unavailable"), wantErr: "ownership unavailable"},
		{name: "delegated query failure", delegatedErr: errors.New("delegations unavailable"), wantErr: "delegations unavailable"},
		{name: "delegation query failure", selfMining: true, owned: []uint64{1}, delegationErr: errors.New("license delegation unavailable"), wantErr: "license delegation unavailable"},
		{name: "empty delegation response", selfMining: true, owned: []uint64{1}, delegations: map[uint64]*minertypes.QueryLicenseDelegationResponse{1: nil}, wantErr: "empty license delegation response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &ChainClient{
					grpcEndpoints: []grpcEndpointConfig{{}},
					licenseClient: ownedLicensesQueryStub{owned: tc.owned, err: tc.ownedErr},
					queryClient: miningLicensesQueryStub{
						delegated: tc.delegated, delegatedErr: tc.delegatedErr,
						delegations: tc.delegations, delegationError: tc.delegationErr,
					},
				}
				licenses, err := c.GetMiningLicenses(context.Background(), "miner", tc.selfMining)
				if tc.wantErr != "" {
					require.ErrorContains(t, err, tc.wantErr)
					return
				}
				require.NoError(t, err)
				require.ElementsMatch(t, tc.want, licenses)
			})
		})
	}
}

type fakeEpochQueryClient struct {
	minertypes.QueryClient
	resp *minertypes.QueryEpochResponse
}

func (f fakeEpochQueryClient) Epoch(context.Context, *minertypes.QueryEpochRequest, ...grpc.CallOption) (*minertypes.QueryEpochResponse, error) {
	return f.resp, nil
}

func TestQueryEpochValidatesSeed(t *testing.T) {
	tests := []struct {
		name    string
		resp    *minertypes.QueryEpochResponse
		wantErr bool
	}{
		{name: "valid", resp: &minertypes.QueryEpochResponse{Epoch: 1, Seed: make([]byte, epochSeedLen)}},
		{name: "nil response", wantErr: true},
		{name: "empty seed", resp: &minertypes.QueryEpochResponse{Epoch: 1}, wantErr: true},
		{name: "short seed", resp: &minertypes.QueryEpochResponse{Epoch: 1, Seed: make([]byte, 4)}, wantErr: true},
		{name: "long seed", resp: &minertypes.QueryEpochResponse{Epoch: 1, Seed: make([]byte, 64)}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := queryEpoch(context.Background(), fakeEpochQueryClient{resp: tt.resp})
			assert.Equal(t, tt.wantErr, err != nil, "err = %v", err)
		})
	}
}

type epochSequenceClient struct {
	minertypes.QueryClient
	epochs []uint64
	next   int
}

func (q *epochSequenceClient) Epoch(context.Context, *minertypes.QueryEpochRequest, ...grpc.CallOption) (*minertypes.QueryEpochResponse, error) {
	epoch := q.epochs[q.next]
	q.next++
	return &minertypes.QueryEpochResponse{Epoch: epoch, Seed: make([]byte, 32)}, nil
}

// processEpoch deduplicates epochs resent after the monitor resets.
func TestMonitorEpochsBackwardsResponse(t *testing.T) {
	for _, tc := range []struct {
		name         string
		epochs, want []uint64
	}{
		{"lagging response", []uint64{100, 99, 100, 101}, []uint64{100, 100, 101}},
		{"inflated response", []uint64{10000, 100, 101, 102}, []uint64{10000, 101, 102}},
		{"repeated response", []uint64{100, 100, 101}, []uint64{100, 101}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c := &ChainClient{grpcEndpoints: []grpcEndpointConfig{{}}, queryClient: &epochSequenceClient{epochs: tc.epochs}}
				events := make(chan *minertypes.QueryEpochResponse, len(tc.epochs))
				done := make(chan error, 1)
				go func() { done <- c.MonitorEpochs(ctx, events) }()
				synctest.Wait()
				for range tc.epochs {
					time.Sleep(6 * time.Second)
					synctest.Wait()
				}
				cancel()
				require.ErrorIs(t, <-done, context.Canceled)
				close(events)
				var got []uint64
				for epoch := range events {
					got = append(got, epoch.Epoch)
				}
				require.Equal(t, tc.want, got)
			})
		})
	}
}

func TestGetCurrentEpochRejectsMalformedEndpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		secondary := grpcEndpointConfig{endpoint: "secondary"}
		c := &ChainClient{
			grpcEndpoints: []grpcEndpointConfig{{endpoint: "primary"}, secondary},
			queryClient:   fakeEpochQueryClient{resp: &minertypes.QueryEpochResponse{Epoch: 10000, Seed: []byte{1}}},
			epochQueryClients: map[grpcEndpointConfig]minertypes.QueryClient{
				secondary: fakeEpochQueryClient{resp: &minertypes.QueryEpochResponse{Epoch: 100, Seed: make([]byte, 32)}},
			},
		}
		epoch, err := c.GetCurrentEpoch(context.Background())
		require.NoError(t, err)
		require.Equal(t, uint64(100), epoch.Epoch)
	})
}
