package client

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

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
