package client

import (
	"context"
	"testing"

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

func TestQueryEpochValidatesResponse(t *testing.T) {
	tests := []struct {
		name    string
		resp    *minertypes.QueryEpochResponse
		wantErr bool
	}{
		{"valid", &minertypes.QueryEpochResponse{Epoch: 1, Seed: make([]byte, epochSeedLen)}, false},
		{"nil response", nil, true},
		{"empty seed", &minertypes.QueryEpochResponse{Epoch: 1}, true},
		{"short seed", &minertypes.QueryEpochResponse{Epoch: 1, Seed: make([]byte, 4)}, true},
		{"long seed", &minertypes.QueryEpochResponse{Epoch: 1, Seed: make([]byte, 64)}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := queryEpoch(context.Background(), fakeEpochQueryClient{resp: tc.resp})
			if (err != nil) != tc.wantErr {
				t.Fatalf("queryEpoch() err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
