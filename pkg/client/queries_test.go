package client

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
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
