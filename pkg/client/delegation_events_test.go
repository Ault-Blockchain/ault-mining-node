package client

import (
	"context"
	"strings"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	licensetypes "github.com/Ault-Blockchain/ault/v2/x/license/types"
	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

func TestDelegationEventCache(t *testing.T) {
	cache := newDelegationEventCache("miner", []uint64{1, 2, 3, 4})
	require.NoError(t, cache.applyEvents([]abci.Event{
		{Type: minertypes.EventTypeBatchDelegate, Attributes: []abci.EventAttribute{{Key: "operator", Value: "miner"}, {Key: "license_ids", Value: "5,6,7,8"}}},
		{Type: minertypes.EventTypeBatchRedelegate, Attributes: []abci.EventAttribute{{Key: "new_operator", Value: "other"}, {Key: "license_ids", Value: "1"}}},
		{Type: minertypes.EventTypeBatchCancelDelegation, Attributes: []abci.EventAttribute{{Key: "license_ids", Value: "2"}}},
		{Type: minertypes.EventTypeBatchRedelegate, Attributes: []abci.EventAttribute{{Key: "new_operator", Value: "removed"}, {Key: "license_ids", Value: "3"}}},
		{Type: minertypes.EventTypeOperatorUnregistered, Attributes: []abci.EventAttribute{{Key: "operator", Value: "removed"}}},
		{Type: licensetypes.EventTypeRevokeLicense, Attributes: []abci.EventAttribute{{Key: "id", Value: "4"}}},
		{Type: licensetypes.EventTypeBurnLicense, Attributes: []abci.EventAttribute{{Key: "id", Value: "6"}}},
		{Type: minertypes.EventTypeBatchRedelegate, Attributes: []abci.EventAttribute{{Key: "new_operator", Value: "other"}, {Key: "license_ids", Value: "7"}}},
		{Type: minertypes.EventTypeBatchCancelDelegation, Attributes: []abci.EventAttribute{{Key: "license_ids", Value: "8"}}},
	}))
	require.ElementsMatch(t, []uint64{1, 2, 3}, cache.licenses())
	cache.advanceEpoch()
	require.ElementsMatch(t, []uint64{3, 5}, cache.licenses(), "later redelegations and cancellations must supersede pending incoming delegations")
}

func TestDelegationEventsMatchEquivalentOperatorAddresses(t *testing.T) {
	operator := sdk.AccAddress(make([]byte, 20)).String()
	uppercase := strings.ToUpper(operator)
	for _, tc := range []struct {
		name       string
		target     string
		unregister string
		want       []uint64
	}{
		{name: "delegated to uppercase operator", target: uppercase, want: []uint64{7}},
		{name: "uppercase operator unregisters", target: operator, unregister: uppercase},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := newDelegationEventCache(operator, nil)
			events := []abci.Event{{
				Type: minertypes.EventTypeBatchDelegate,
				Attributes: []abci.EventAttribute{
					{Key: minertypes.AttributeKeyOperator, Value: tc.target},
					{Key: minertypes.AttributeKeyLicenseIDs, Value: "7"},
				},
			}}
			if tc.unregister != "" {
				events = append(events, abci.Event{
					Type: minertypes.EventTypeOperatorUnregistered,
					Attributes: []abci.EventAttribute{
						{Key: minertypes.AttributeKeyOperator, Value: tc.unregister},
					},
				})
			}
			require.NoError(t, cache.applyEvents(events))
			cache.advanceEpoch()
			require.ElementsMatch(t, tc.want, cache.licenses())
		})
	}
}

func TestDelegatedBlockAppliesQueuedChangesBeforeTransactions(t *testing.T) {
	cache := newDelegationEventCache("miner", []uint64{1, 3})
	cache.pending[2] = "miner"
	state := &miningEpochState{cache: cache, height: 9}
	client := &ChainClient{}
	epochStart := func(epoch string) abci.Event {
		return abci.Event{Type: minertypes.EventTypeEpochStart, Attributes: []abci.EventAttribute{
			{Key: "epoch", Value: epoch},
			{Key: "seed", Value: strings.Repeat("ab", 32)},
			{Key: "threshold", Value: strings.Repeat("ff", 32)},
		}}
	}
	cancel := func(id string) []abci.Event {
		return []abci.Event{{
			Type:       minertypes.EventTypeBatchCancelDelegation,
			Attributes: []abci.EventAttribute{{Key: "license_ids", Value: id}},
		}}
	}
	require.NoError(t, client.applyMiningBlock(context.Background(), false, state, &ctypes.ResultBlockResults{
		Height: 10,
		FinalizeBlockEvents: []abci.Event{
			epochStart("100"),
			{Type: licensetypes.EventTypeRevokeLicense, Attributes: []abci.EventAttribute{{Key: "id", Value: "3"}}},
		},
		TxsResults: []*abci.ExecTxResult{{Events: cancel("2")}, {Code: 17, Events: cancel("1")}},
	}))
	require.Equal(t, uint64(100), state.epoch.Epoch)
	require.ElementsMatch(t, []uint64{1, 2}, cache.licenses(), "cancellation in the epoch-start block is still pending")
	require.NoError(t, client.applyMiningBlock(context.Background(), false, state, &ctypes.ResultBlockResults{
		Height: 11, FinalizeBlockEvents: []abci.Event{epochStart("101")},
	}))
	require.Equal(t, uint64(101), state.epoch.Epoch)
	require.Equal(t, []uint64{1}, cache.licenses(), "only successful cancellations should take effect")
}
