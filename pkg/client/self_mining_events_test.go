package client

import (
	"context"
	"strings"
	"sync"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	grpctypes "github.com/cosmos/cosmos-sdk/types/grpc"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	licensetypes "github.com/Ault-Blockchain/ault/v2/x/license/types"
	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

type selfMiningBootstrapQuery struct {
	licensetypes.QueryClient
	mu      sync.Mutex
	heights []string
}

func (q *selfMiningBootstrapQuery) LicensesByOwner(ctx context.Context, _ *licensetypes.QueryLicensesByOwnerRequest, _ ...grpc.CallOption) (*licensetypes.QueryLicensesByOwnerResponse, error) {
	q.recordHeight(ctx)
	return &licensetypes.QueryLicensesByOwnerResponse{Licenses: []*licensetypes.License{
		{Id: 2, Status: licensetypes.LICENSE_STATUS_ACTIVE},
		{Id: 3, Status: licensetypes.LICENSE_STATUS_ACTIVE},
		{Id: 4, Status: licensetypes.LICENSE_STATUS_ACTIVE},
		{Id: 6, Status: licensetypes.LICENSE_STATUS_ACTIVE},
		{Id: 8, Status: licensetypes.LICENSE_STATUS_ACTIVE},
	}}, nil
}

func (q *selfMiningBootstrapQuery) recordHeight(ctx context.Context) {
	q.mu.Lock()
	defer q.mu.Unlock()
	md, _ := metadata.FromOutgoingContext(ctx)
	q.heights = append(q.heights, strings.Join(md.Get(grpctypes.GRPCBlockHeightHeader), ","))
}

type selfMiningDelegationQuery struct {
	minertypes.QueryClient
	bootstrap *selfMiningBootstrapQuery
}

func (q selfMiningDelegationQuery) LicenseDelegation(ctx context.Context, req *minertypes.QueryLicenseDelegationRequest, _ ...grpc.CallOption) (*minertypes.QueryLicenseDelegationResponse, error) {
	q.bootstrap.recordHeight(ctx)
	return &minertypes.QueryLicenseDelegationResponse{IsDelegated: req.LicenseId == 4}, nil
}

func TestSelfMiningAppliesOwnershipAndDelegationEventsToPinnedSnapshot(t *testing.T) {
	query := &selfMiningBootstrapQuery{}
	c := &ChainClient{
		address:       make([]byte, 20),
		grpcEndpoints: []grpcEndpointConfig{{}},
		licenseClient: query,
		queryClient:   selfMiningDelegationQuery{bootstrap: query},
	}
	owner := c.address.String()
	other := "another-owner"
	event := func(name string, attributes ...string) abci.Event {
		evt := abci.Event{Type: name}
		for i := 0; i < len(attributes); i += 2 {
			evt.Attributes = append(evt.Attributes, abci.EventAttribute{Key: attributes[i], Value: attributes[i+1]})
		}
		return evt
	}
	epochStart := func(epoch string) abci.Event {
		return event(minertypes.EventTypeEpochStart, "epoch", epoch, "seed", strings.Repeat("ab", 32), "threshold", strings.Repeat("ff", 32))
	}
	state := &miningEpochState{}
	require.NoError(t, c.applyMiningBlock(context.Background(), true, state, &ctypes.ResultBlockResults{Height: 9}))
	require.Nil(t, state.epoch, "self-mining waits for an epoch boundary before loading a snapshot")
	require.Empty(t, query.heights)
	require.NoError(t, c.applyMiningBlock(context.Background(), true, state, &ctypes.ResultBlockResults{
		Height: 10,
		TxsResults: []*abci.ExecTxResult{{Events: []abci.Event{
			event(licensetypes.EventTypeTransferLicense, "id", "1", "from", owner, "to", other),
			event(licensetypes.EventTypeTransferLicense, "id", "2", "from", other, "to", strings.ToUpper(owner)),
			event(licensetypes.EventTypeBatchMintLicense, "first_id", "5", "last_id", "6", "recipients", other+","+owner),
			event(minertypes.EventTypeBatchDelegate, "owner", owner, "license_ids", "3", "operator", "operator-a"),
			event(minertypes.EventTypeBatchCancelDelegation, "owner", owner, "license_ids", "4"),
			event(minertypes.EventTypeBatchDelegate, "owner", owner, "license_ids", "8", "operator", "operator-b"),
		}}},
		FinalizeBlockEvents: []abci.Event{epochStart("100")},
	}))
	require.ElementsMatch(t, []uint64{1, 3, 6, 8}, state.cache.licenses())

	require.NoError(t, c.applyMiningBlock(context.Background(), true, state, &ctypes.ResultBlockResults{
		Height: 11,
		TxsResults: []*abci.ExecTxResult{
			{Code: 17, Events: []abci.Event{event(licensetypes.EventTypeMintLicense, "id", "9", "to", owner)}},
			{Events: []abci.Event{event(minertypes.EventTypeOperatorUnregistered, "operator", "OPERATOR-B")}},
		},
		FinalizeBlockEvents: []abci.Event{event(licensetypes.EventTypeRevokeLicense, "id", "6")},
	}))
	require.ElementsMatch(t, []uint64{1, 3, 8}, state.cache.licenses())

	require.NoError(t, c.applyMiningBlock(context.Background(), true, state, &ctypes.ResultBlockResults{
		Height: 12, FinalizeBlockEvents: []abci.Event{epochStart("101")},
	}))
	require.Equal(t, int64(12), state.height)
	require.Equal(t, uint64(101), state.epoch.Epoch)
	require.ElementsMatch(t, []uint64{2, 4, 8}, state.cache.licenses())
	require.Equal(t, []string{"10", "10", "10", "10", "10", "10"}, query.heights, "all snapshot queries must use the same block height")
}
