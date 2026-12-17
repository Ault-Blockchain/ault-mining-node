package client

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"sync"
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

const (
	maxMiningReplayBlocks   = 256
	miningReplayConcurrency = 8
)

type miningEventCache interface {
	advanceEpoch()
	applyEvents([]abci.Event) error
	licenses() []uint64
}

type miningEpochState struct {
	cache          miningEventCache
	height         int64
	epoch          *minertypes.QueryEpochResponse
	publishedEpoch *minertypes.QueryEpochResponse
	rebaseline     bool
}

// MonitorMiningEpochs publishes indexed licenses on each epoch change for delegated
// mining and on every indexed block for self-mining. A nil epoch invalidates the
// self-mining snapshot while the stream is interrupted.
func (c *ChainClient) MonitorMiningEpochs(ctx context.Context, selfMining bool, publish func(*minertypes.QueryEpochResponse, time.Time, []uint64)) error {
	state := &miningEpochState{}
	for ctx.Err() == nil {
		for i, endpoint := range c.rpcEndpoints {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			err := c.monitorMiningBlocks(ctx, endpoint, selfMining, state, publish)
			if selfMining {
				publish(nil, time.Time{}, nil)
			}
			if err != nil && ctx.Err() == nil {
				metricChainReachable.Set(0)
				var endpointErr *url.Error
				if errors.As(err, &endpointErr) {
					// The URL in parse and transport errors may contain credentials.
					err = endpointErr.Err
				}
				log.Printf("Block subscription interrupted on RPC endpoint %d: %v", i+1, err)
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

func (c *ChainClient) monitorMiningBlocks(ctx context.Context, endpoint string, selfMining bool, state *miningEpochState, publish func(*minertypes.QueryEpochResponse, time.Time, []uint64)) error {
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
			// Subscription delivery can lose events during reconnects or under load.
			if gap := height - state.height - 1; state.height > 0 && gap > 0 {
				if gap > maxMiningReplayBlocks {
					log.Printf("Discarding mining license snapshot after missing %d blocks", gap)
					*state = miningEpochState{}
					if selfMining {
						publish(nil, time.Time{}, nil)
					}
				} else if err := c.replayMiningBlocks(ctx, rpc, selfMining, state, height); err != nil {
					return err
				}
			}
			if err := c.applyMiningBlock(ctx, selfMining, state, &ctypes.ResultBlockResults{
				Height: height, TxsResults: block.ResultFinalizeBlock.TxResults, FinalizeBlockEvents: block.ResultFinalizeBlock.Events,
			}); err != nil {
				return err
			}
			metricChainReachable.Set(1)
			if state.epoch != nil && (selfMining || state.epoch != state.publishedEpoch) {
				state.publishedEpoch = state.epoch
				publish(state.epoch, block.Block.Time, state.cache.licenses())
			}
		}
	}
}

func (c *ChainClient) replayMiningBlocks(ctx context.Context, rpc *cmthttp.HTTP, selfMining bool, state *miningEpochState, height int64) error {
	type fetchedBlock struct {
		results *ctypes.ResultBlockResults
		err     error
	}
	for first := state.height + 1; first < height; first += miningReplayConcurrency {
		blocks := make([]fetchedBlock, min(miningReplayConcurrency, height-first))
		var fetches sync.WaitGroup
		for i := range blocks {
			fetches.Go(func() {
				blocks[i].results, blocks[i].err = c.recoverMiningBlock(ctx, rpc, first+int64(i))
			})
		}
		fetches.Wait()
		// Keep each applied height so another endpoint can resume at the first gap.
		for i, block := range blocks {
			if block.err != nil {
				return fmt.Errorf("could not recover block %d: %w", first+int64(i), block.err)
			}
			if err := c.applyMiningBlock(ctx, selfMining, state, block.results); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *ChainClient) recoverMiningBlock(ctx context.Context, rpc *cmthttp.HTTP, height int64) (*ctypes.ResultBlockResults, error) {
	var lastErr error
	for attempt := range 2 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(rpcRetryDelay):
			}
		}
		queryCtx, cancel := context.WithTimeout(ctx, c.miningQueryTimeout())
		results, err := rpc.BlockResults(queryCtx, &height)
		cancel()
		if err == nil {
			if results != nil && results.Height == height {
				return results, nil
			}
			err = fmt.Errorf("unexpected block results")
		}
		lastErr = err
	}
	return nil, lastErr
}

func (c *ChainClient) applyMiningBlock(ctx context.Context, selfMining bool, state *miningEpochState, block *ctypes.ResultBlockResults) error {
	epoch, err := epochFromBlock(block.FinalizeBlockEvents)
	if err != nil {
		return err
	}
	if state.cache == nil || (state.rebaseline && epoch != nil) {
		if selfMining && epoch == nil {
			return nil
		}
		queryCtx := metadata.AppendToOutgoingContext(ctx, grpctypes.GRPCBlockHeightHeader, strconv.FormatInt(block.Height, 10))
		baselineEpoch := epoch
		if baselineEpoch == nil {
			epochCtx, cancel := context.WithTimeout(queryCtx, c.miningQueryTimeout())
			baselineEpoch, err = c.GetCurrentEpoch(epochCtx)
			cancel()
			if err != nil {
				return fmt.Errorf("could not load epoch at height %d: %w", block.Height, err)
			}
		}
		owner := c.address.String()
		started := time.Now()
		licenses, err := c.GetMiningLicenses(queryCtx, owner, selfMining)
		if err != nil {
			return fmt.Errorf("could not load license snapshot at height %d: %w", block.Height, err)
		}
		if selfMining {
			state.cache = newSelfMiningEventCache(owner, licenses)
		} else {
			state.cache = newDelegationEventCache(owner, licenses)
		}
		state.epoch = baselineEpoch
		// A mid-epoch snapshot omits changes queued before the stream started.
		// Reload at the next boundary once the chain has applied them.
		state.rebaseline = epoch == nil
		log.Printf("Loaded %d mining licenses at block %d in %s", len(licenses), block.Height, time.Since(started).Round(time.Millisecond))
	}
	if epoch != nil {
		state.cache.advanceEpoch()
		state.epoch = epoch
	}
	if err := state.applyBlockEvents(block); err != nil {
		// An invalid event may have left the cache partially updated.
		*state = miningEpochState{}
		return err
	}
	state.height = block.Height
	return nil
}

func (state *miningEpochState) applyBlockEvents(block *ctypes.ResultBlockResults) error {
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
