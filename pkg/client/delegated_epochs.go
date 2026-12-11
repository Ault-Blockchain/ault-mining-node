package client

import (
	"context"
	"encoding/hex"
	"fmt"
	"log"
	"strconv"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cmthttp "github.com/cometbft/cometbft/rpc/client/http"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	jsonrpcclient "github.com/cometbft/cometbft/rpc/jsonrpc/client"
	cmttypes "github.com/cometbft/cometbft/types"
	grpctypes "github.com/cosmos/cosmos-sdk/types/grpc"
	"google.golang.org/grpc/metadata"

	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

type miningEventCache interface {
	advanceEpoch()
	applyEvents([]abci.Event) error
	licenses() []uint64
}

type miningEpochState struct {
	cache  miningEventCache
	height int64
	epoch  *minertypes.QueryEpochResponse
}

// MonitorDelegatedEpochs publishes the epoch and license snapshot derived from committed blocks.
func (c *ChainClient) MonitorDelegatedEpochs(ctx context.Context, publish func(*minertypes.QueryEpochResponse, []uint64)) error {
	return c.monitorMiningEpochs(ctx, false, func(info *minertypes.QueryEpochResponse, _ int64, _ time.Time, licenses []uint64) {
		publish(info, licenses)
	})
}

// MonitorSelfMiningEpochs reports the latest indexed self-mining snapshot.
// A nil epoch marks an interrupted stream until its block history is caught up again.
func (c *ChainClient) MonitorSelfMiningEpochs(ctx context.Context, publish func(*minertypes.QueryEpochResponse, int64, time.Time, []uint64)) error {
	return c.monitorMiningEpochs(ctx, true, publish)
}

func (c *ChainClient) monitorMiningEpochs(ctx context.Context, selfMining bool, publish func(*minertypes.QueryEpochResponse, int64, time.Time, []uint64)) error {
	state := &miningEpochState{}
	for ctx.Err() == nil {
		for _, endpoint := range c.rpcEndpoints {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			err := c.monitorMiningBlocks(ctx, endpoint, selfMining, state, publish)
			if selfMining {
				publish(nil, 0, time.Time{}, nil)
			}
			if err != nil && ctx.Err() == nil {
				metricChainReachable.Set(0)
				log.Printf("Block subscription interrupted on %s: %v", endpoint, err)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(rpcRetryDelay):
		}
	}
	return ctx.Err()
}

func (c *ChainClient) monitorMiningBlocks(ctx context.Context, endpoint string, selfMining bool, state *miningEpochState, publish func(*minertypes.QueryEpochResponse, int64, time.Time, []uint64)) error {
	httpClient, err := jsonrpcclient.DefaultHTTPClient(endpoint)
	if err != nil {
		return err
	}
	defer httpClient.CloseIdleConnections()
	rpc, err := cmthttp.NewWithClient(endpoint, "/websocket", httpClient)
	if err != nil {
		return err
	}

	conn, err := dialBlockSubscription(ctx, endpoint)
	if err != nil {
		return err
	}
	defer conn.Close()

	events := make(chan ctypes.ResultEvent, 64)
	streamErr := make(chan error, 1)
	go func() {
		defer close(events)
		streamErr <- receiveBlockEvents(conn, events)
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(30 * time.Second):
			return fmt.Errorf("timed out waiting for a new block")
		case event, ok := <-events:
			if !ok {
				return <-streamErr
			}
			block, ok := event.Data.(cmttypes.EventDataNewBlock)
			if !ok || block.Block == nil || block.Block.ChainID != c.chainID {
				return fmt.Errorf("unexpected new block event for chain %s", c.chainID)
			}
			if len(block.Block.Txs) != len(block.ResultFinalizeBlock.TxResults) {
				return fmt.Errorf("missing transaction results at height %d", block.Block.Height)
			}
			height := block.Block.Height
			if height <= state.height {
				continue
			}
			previousEpoch := state.epoch
			// Subscription delivery can lose events during reconnects or under load.
			for missing := state.height + 1; state.height > 0 && missing < height; missing++ {
				queryCtx, cancel := context.WithTimeout(ctx, licenseQueryTimeout)
				results, err := rpc.BlockResults(queryCtx, &missing)
				cancel()
				if err != nil || results == nil || results.Height != missing {
					*state = miningEpochState{}
					return fmt.Errorf("could not recover block %d: %v", missing, err)
				}
				if err := c.applyMiningBlock(ctx, selfMining, state, results); err != nil {
					*state = miningEpochState{}
					return err
				}
			}
			if err := c.applyMiningBlock(ctx, selfMining, state, &ctypes.ResultBlockResults{
				Height: height, TxsResults: block.ResultFinalizeBlock.TxResults, FinalizeBlockEvents: block.ResultFinalizeBlock.Events,
			}); err != nil {
				*state = miningEpochState{}
				return err
			}
			metricChainReachable.Set(1)
			if state.epoch != nil && (selfMining || state.epoch != previousEpoch) {
				publish(state.epoch, state.height, block.Block.Time, state.cache.licenses())
			}
		}
	}
}

func (c *ChainClient) applyMiningBlock(ctx context.Context, selfMining bool, state *miningEpochState, block *ctypes.ResultBlockResults) error {
	epoch, err := epochFromBlock(block.FinalizeBlockEvents)
	if err != nil {
		return err
	}
	if state.cache == nil {
		if epoch == nil {
			return nil
		}
		// Establish the baseline at the first observed epoch boundary. The committed
		// snapshot includes the queue just applied by BeginBlock. Any delegation txs
		// in this same block are still pending for the following epoch.
		queryCtx := metadata.AppendToOutgoingContext(ctx, grpctypes.GRPCBlockHeightHeader, strconv.FormatInt(block.Height, 10))
		owner := c.address.String()
		licenses, err := c.GetMiningLicenses(queryCtx, owner, selfMining)
		if err != nil {
			return fmt.Errorf("could not load license snapshot at height %d: %w", block.Height, err)
		}
		if selfMining {
			state.cache = newSelfMiningEventCache(owner, licenses)
		} else {
			state.cache = newDelegationEventCache(owner, licenses)
		}
		log.Printf("Loaded %d mining licenses at block %d", len(licenses), block.Height)
	}
	if epoch != nil {
		state.cache.advanceEpoch()
		state.epoch = epoch
	}
	for _, tx := range block.TxsResults {
		if tx == nil {
			return fmt.Errorf("missing transaction result at height %d", block.Height)
		}
		if tx.Code != 0 {
			continue
		}
		if err := state.cache.applyEvents(tx.Events); err != nil {
			return fmt.Errorf("could not apply license events at height %d: %w", block.Height, err)
		}
	}
	// Governance may emit license events while executing proposals in EndBlock.
	if err := state.cache.applyEvents(block.FinalizeBlockEvents); err != nil {
		return fmt.Errorf("could not apply end-block license events at height %d: %w", block.Height, err)
	}
	if cache, ok := state.cache.(*selfMiningEventCache); ok {
		cache.initialBlock = false
	}
	state.height = block.Height
	return nil
}

func epochFromBlock(events []abci.Event) (*minertypes.QueryEpochResponse, error) {
	for i := len(events) - 1; i >= 0; i-- {
		event := events[i]
		if event.Type != minertypes.EventTypeEpochStart {
			continue
		}
		epoch, epochErr := strconv.ParseUint(eventAttribute(event, minertypes.AttributeKeyEpoch), 10, 64)
		seed, seedErr := hex.DecodeString(eventAttribute(event, minertypes.AttributeKeySeed))
		threshold, thresholdErr := hex.DecodeString(eventAttribute(event, minertypes.AttributeKeyThreshold))
		if epochErr != nil || seedErr != nil || thresholdErr != nil || len(seed) != epochSeedLen || len(threshold) != 32 {
			return nil, fmt.Errorf("invalid epoch start event")
		}
		return &minertypes.QueryEpochResponse{Epoch: epoch, Seed: seed, Threshold: threshold}, nil
	}
	return nil, nil
}
