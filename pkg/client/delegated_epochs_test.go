package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/p2p"
	cmthttp "github.com/cometbft/cometbft/rpc/client/http"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	rpctypes "github.com/cometbft/cometbft/rpc/jsonrpc/types"
	cmttypes "github.com/cometbft/cometbft/types"
	grpctypes "github.com/cosmos/cosmos-sdk/types/grpc"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	licensetypes "github.com/Ault-Blockchain/ault/v2/x/license/types"
	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

func TestMiningSubscriptionDoesNotLogRPCCredentials(t *testing.T) {
	var output bytes.Buffer
	previousWriter := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previousWriter) })

	synctest.Test(t, func(t *testing.T) {
		c := &ChainClient{rpcEndpoints: []string{
			"invalid://rpc-user:rpc-password@rpc.example?token=secret-token",
			"https://rpc-user:rpc-password@bad%host?token=secret-token",
		}}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- c.MonitorMiningEpochs(ctx, false, nil) }()
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	})

	require.NotContains(t, output.String(), "rpc-user")
	require.NotContains(t, output.String(), "rpc-password")
	require.NotContains(t, output.String(), "secret-token")
	require.Contains(t, output.String(), "RPC endpoint 1")
	require.Contains(t, output.String(), "RPC endpoint 2")
}

type delegatedBlockLicenseQuery struct {
	minertypes.QueryClient
}

func (delegatedBlockLicenseQuery) DelegatedLicenses(context.Context, *minertypes.QueryDelegatedLicensesRequest, ...grpc.CallOption) (*minertypes.QueryDelegatedLicensesResponse, error) {
	return &minertypes.QueryDelegatedLicensesResponse{LicenseIds: []uint64{7}}, nil
}

type delegatedRestartQuery struct {
	minertypes.QueryClient
	epochHeights        []string
	snapshotHeights     []string
	epochHasDeadline    bool
	snapshotHasDeadline bool
	snapshotDelay       time.Duration
}

func (q *delegatedRestartQuery) Epoch(ctx context.Context, _ *minertypes.QueryEpochRequest, _ ...grpc.CallOption) (*minertypes.QueryEpochResponse, error) {
	md, _ := metadata.FromOutgoingContext(ctx)
	q.epochHeights = append(q.epochHeights, md.Get(grpctypes.GRPCBlockHeightHeader)...)
	_, q.epochHasDeadline = ctx.Deadline()
	return &minertypes.QueryEpochResponse{Epoch: 100, Seed: make([]byte, 32), Threshold: make([]byte, 32)}, nil
}

func (q *delegatedRestartQuery) DelegatedLicenses(ctx context.Context, _ *minertypes.QueryDelegatedLicensesRequest, _ ...grpc.CallOption) (*minertypes.QueryDelegatedLicensesResponse, error) {
	md, _ := metadata.FromOutgoingContext(ctx)
	height := strings.Join(md.Get(grpctypes.GRPCBlockHeightHeader), ",")
	q.snapshotHeights = append(q.snapshotHeights, height)
	_, q.snapshotHasDeadline = ctx.Deadline()
	if q.snapshotDelay > 0 {
		select {
		case <-time.After(q.snapshotDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	switch height {
	case "10":
		return &minertypes.QueryDelegatedLicensesResponse{LicenseIds: []uint64{1}}, nil
	case "12":
		return &minertypes.QueryDelegatedLicensesResponse{LicenseIds: []uint64{2}}, nil
	default:
		return nil, fmt.Errorf("unexpected snapshot height %q", height)
	}
}

func TestMiningReplayBootstrapsAtRecoveredEpochBoundary(t *testing.T) {
	query := &delegatedRestartQuery{}
	c := &ChainClient{address: make([]byte, 20), grpcEndpoints: []grpcEndpointConfig{{}}, queryClient: query}
	state := &miningEpochState{cache: newDelegationEventCache(c.address.String(), []uint64{1}), height: 10, rebaseline: true}
	server := newMiningReplayTestServer(t, 0, func(_ context.Context, height int64) (*ctypes.ResultBlockResults, error) {
		result := &ctypes.ResultBlockResults{Height: height}
		switch height {
		case 12:
			result.FinalizeBlockEvents = replayTestEpoch("101")
			result.TxsResults = []*abci.ExecTxResult{{Events: []abci.Event{{
				Type: minertypes.EventTypeBatchDelegate,
				Attributes: []abci.EventAttribute{
					{Key: minertypes.AttributeKeyOperator, Value: c.address.String()},
					{Key: minertypes.AttributeKeyLicenseIDs, Value: "7"},
				},
			}}}}
		case 13:
			result.FinalizeBlockEvents = replayTestEpoch("102")
		}
		return result, nil
	})
	rpc, err := cmthttp.New(server.URL, "/websocket")
	require.NoError(t, err)
	require.NoError(t, c.replayMiningBlocks(context.Background(), rpc, false, state, 14))
	require.EqualValues(t, 13, state.height)
	require.EqualValues(t, 102, state.epoch.Epoch)
	require.ElementsMatch(t, []uint64{2, 7}, state.cache.licenses())
	require.Equal(t, []string{"12"}, query.snapshotHeights)
	require.False(t, query.snapshotHasDeadline)
}

func TestSlowMiningSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cancelAfter time.Duration
	}{
		{name: "completes past normal query timeout"},
		{name: "stops when caller cancels", cancelAfter: 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				query := &delegatedRestartQuery{snapshotDelay: 45 * time.Second}
				c := &ChainClient{address: make([]byte, 20), grpcEndpoints: []grpcEndpointConfig{{}}, queryClient: query, queryTimeout: 30 * time.Second}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if tc.cancelAfter > 0 {
					timer := time.AfterFunc(tc.cancelAfter, cancel)
					defer timer.Stop()
				}
				state := &miningEpochState{}
				err := c.applyMiningBlock(ctx, false, state, &ctypes.ResultBlockResults{Height: 10})
				if tc.cancelAfter > 0 {
					require.ErrorIs(t, err, context.Canceled)
					require.Nil(t, state.cache)
					return
				}
				require.NoError(t, err)
				require.Equal(t, []uint64{1}, state.cache.licenses())
				require.False(t, query.epochHasDeadline)
				require.False(t, query.snapshotHasDeadline)
			})
		})
	}
}

func TestMiningStreamResumesAfterBackfillFailureAndPublishesRecoveredEpoch(t *testing.T) {
	c := &ChainClient{chainID: "ault-test", queryTimeout: 750 * time.Millisecond}
	state := &miningEpochState{cache: newDelegationEventCache("miner", []uint64{7}), height: 10, epoch: &minertypes.QueryEpochResponse{Epoch: 100}}
	first := newMiningReplayTestServer(t, 13, func(ctx context.Context, height int64) (*ctypes.ResultBlockResults, error) {
		if height != 11 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return &ctypes.ResultBlockResults{Height: 11, FinalizeBlockEvents: replayTestEpoch("101")}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var published []uint64
	publish := func(epoch *minertypes.QueryEpochResponse, _ time.Time, licenses []uint64) {
		published = append(published, epoch.Epoch)
		require.Equal(t, []uint64{7}, licenses)
		cancel()
	}
	err := c.monitorMiningBlocks(ctx, first.URL, false, state, publish)
	require.ErrorContains(t, err, "could not recover block 12")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.EqualValues(t, 11, state.height)
	require.Empty(t, published)
	second := newMiningReplayTestServer(t, 13, func(_ context.Context, height int64) (*ctypes.ResultBlockResults, error) {
		if height != 12 {
			return nil, fmt.Errorf("already applied block %d requested again", height)
		}
		return &ctypes.ResultBlockResults{Height: 12}, nil
	})
	require.ErrorIs(t, c.monitorMiningBlocks(ctx, second.URL, false, state, publish), context.Canceled)
	require.Equal(t, []uint64{101}, published)
	require.EqualValues(t, 13, state.height)
}

func replayTestEpoch(epoch string) []abci.Event {
	return []abci.Event{{Type: minertypes.EventTypeEpochStart, Attributes: []abci.EventAttribute{
		{Key: minertypes.AttributeKeyEpoch, Value: epoch},
		{Key: minertypes.AttributeKeySeed, Value: strings.Repeat("ab", 32)},
		{Key: minertypes.AttributeKeyThreshold, Value: strings.Repeat("ff", 32)},
	}}}
}

func newMiningReplayTestServer(t *testing.T, tip int64, blockResults func(context.Context, int64) (*ctypes.ResultBlockResults, error)) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request rpctypes.RPCRequest
		if r.URL.Path == "/websocket" {
			upgrader := websocket.Upgrader{}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			if err := conn.ReadJSON(&request); err != nil {
				return
			}
			event := &ctypes.ResultEvent{Query: newBlockQuery, Data: cmttypes.EventDataNewBlock{
				Block: &cmttypes.Block{Header: cmttypes.Header{ChainID: "ault-test", Height: tip}},
			}}
			if conn.WriteJSON(rpctypes.NewRPCSuccessResponse(request.ID, event)) == nil {
				_, _, _ = conn.ReadMessage()
			}
			return
		}
		var params map[string]json.RawMessage
		if json.NewDecoder(r.Body).Decode(&request) != nil || request.Method != "block_results" || json.Unmarshal(request.Params, &params) != nil {
			http.Error(w, "expected block_results", http.StatusBadRequest)
			return
		}
		height, err := strconv.ParseInt(strings.Trim(string(params["height"]), `"`), 10, 64)
		if err != nil {
			http.Error(w, "invalid height", http.StatusBadRequest)
			return
		}
		result, err := blockResults(r.Context(), height)
		if err != nil {
			_ = json.NewEncoder(w).Encode(rpctypes.RPCInternalError(request.ID, err))
			return
		}
		_ = json.NewEncoder(w).Encode(rpctypes.NewRPCSuccessResponse(request.ID, result))
	}))
	t.Cleanup(server.Close)
	return server
}

func TestDelegatedMiningRestartsMidEpochAndRebuildsAtNextBoundary(t *testing.T) {
	query := &delegatedRestartQuery{}
	c := &ChainClient{address: make([]byte, 20), grpcEndpoints: []grpcEndpointConfig{{}}, queryClient: query, queryTimeout: 45 * time.Second}
	state := &miningEpochState{}
	ctx := context.Background()

	require.NoError(t, c.applyMiningBlock(ctx, false, state, &ctypes.ResultBlockResults{Height: 10}))
	require.NotNil(t, state.epoch)
	require.Equal(t, uint64(100), state.epoch.Epoch)
	require.Equal(t, int64(10), state.height)
	require.Equal(t, []uint64{1}, state.cache.licenses())
	require.Equal(t, []string{"10"}, query.epochHeights)
	require.Equal(t, []string{"10"}, query.snapshotHeights)

	require.NoError(t, c.applyMiningBlock(ctx, false, state, &ctypes.ResultBlockResults{Height: 11}))
	require.Equal(t, []string{"10"}, query.snapshotHeights)
	require.NoError(t, c.applyMiningBlock(ctx, false, state, &ctypes.ResultBlockResults{
		Height:              12,
		FinalizeBlockEvents: replayTestEpoch("101"),
		TxsResults: []*abci.ExecTxResult{{Events: []abci.Event{{
			Type: minertypes.EventTypeBatchDelegate,
			Attributes: []abci.EventAttribute{
				{Key: minertypes.AttributeKeyOperator, Value: c.address.String()},
				{Key: minertypes.AttributeKeyLicenseIDs, Value: "3"},
			},
		}}}},
	}))
	require.Equal(t, uint64(101), state.epoch.Epoch)
	require.Equal(t, []uint64{2}, state.cache.licenses(), "the boundary snapshot includes delegations queued before restart")

	require.NoError(t, c.applyMiningBlock(ctx, false, state, &ctypes.ResultBlockResults{Height: 13, FinalizeBlockEvents: replayTestEpoch("102")}))
	require.Equal(t, uint64(102), state.epoch.Epoch)
	require.ElementsMatch(t, []uint64{2, 3}, state.cache.licenses(), "events from the boundary block apply in the following epoch")
	require.Equal(t, []string{"10"}, query.epochHeights)
	require.Equal(t, []string{"10", "12"}, query.snapshotHeights)
	require.False(t, query.epochHasDeadline)
	require.False(t, query.snapshotHasDeadline)
}

func TestDelegatedBlockSubscriptionFailsOverAfterStalledHandshake(t *testing.T) {
	const chainID = "ault-test"
	const blockQuery = "tm.event='NewBlock'"

	release := make(chan struct{})
	stalled := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(release)
		stalled.Close()
	}()

	serverErr := make(chan error, 1)
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			serverErr <- err
			return
		}
		defer conn.Close()

		var request rpctypes.RPCRequest
		if err := conn.ReadJSON(&request); err != nil {
			serverErr <- err
			return
		}
		var params map[string]string
		if err := json.Unmarshal(request.Params, &params); err != nil || request.Method != "subscribe" || params["query"] != blockQuery {
			serverErr <- fmt.Errorf("unexpected subscription request %v", request)
			return
		}
		if err := conn.WriteJSON(rpctypes.NewRPCSuccessResponse(request.ID, &ctypes.ResultSubscribe{})); err != nil {
			serverErr <- err
			return
		}
		block := cmttypes.EventDataNewBlock{
			Block: &cmttypes.Block{Header: cmttypes.Header{ChainID: chainID, Height: 10}},
			ResultFinalizeBlock: abci.ResponseFinalizeBlock{Events: []abci.Event{{
				Type: minertypes.EventTypeEpochStart,
				Attributes: []abci.EventAttribute{
					{Key: minertypes.AttributeKeyEpoch, Value: "100"},
					{Key: minertypes.AttributeKeySeed, Value: strings.Repeat("ab", 32)},
					{Key: minertypes.AttributeKeyThreshold, Value: strings.Repeat("ff", 32)},
				},
			}}},
		}
		event := &ctypes.ResultEvent{Query: blockQuery, Data: block}
		if err := conn.WriteJSON(rpctypes.NewRPCSuccessResponse(request.ID, event)); err != nil {
			serverErr <- err
		}
	}))
	defer healthy.Close()

	c := &ChainClient{
		chainID:       chainID,
		rpcEndpoints:  []string{stalled.URL, healthy.URL},
		grpcEndpoints: []grpcEndpointConfig{{}},
		queryClient:   delegatedBlockLicenseQuery{},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	type snapshot struct {
		epoch    uint64
		licenses []uint64
	}
	published := make(chan snapshot, 1)
	done := make(chan error, 1)
	go func() {
		done <- c.MonitorMiningEpochs(ctx, false, func(info *minertypes.QueryEpochResponse, _ time.Time, ids []uint64) {
			published <- snapshot{info.Epoch, ids}
		})
	}()

	select {
	case got := <-published:
		require.Equal(t, snapshot{100, []uint64{7}}, got)
	case err := <-serverErr:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal("healthy endpoint did not publish an epoch after the first handshake stalled")
	}
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
}

func TestSelfMiningStreamReplaysMissingBlocksBeforePublishing(t *testing.T) {
	testSelfMiningStreamGap(t, 1, false, false, []uint64{2, 3, 6, 8, 9})
}

func TestSelfMiningStreamRebuildsAtBoundaryAfterLargeGap(t *testing.T) {
	testSelfMiningStreamGap(t, 1000, true, false, []uint64{2, 3, 6, 8})
}

func TestSelfMiningStreamRetriesTransientBackfillFailure(t *testing.T) {
	testSelfMiningStreamGap(t, 1, false, true, []uint64{2, 3, 6, 8, 9})
}

func testSelfMiningStreamGap(t *testing.T, gap int64, rebuild, failFirstRequest bool, wantLicenses []uint64) {
	t.Helper()
	const chainID = "ault-test"
	const blockQuery = "tm.event='NewBlock'"
	const firstHeight = 10
	tipHeight := firstHeight + gap + 1
	query := &selfMiningBootstrapQuery{}
	c := &ChainClient{
		address: make([]byte, 20), chainID: chainID, grpcEndpoints: []grpcEndpointConfig{{}},
		licenseClient: query, queryClient: selfMiningDelegationQuery{bootstrap: query},
	}
	baseTime := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	tipTime := baseTime.Add(2 * time.Second)
	epochEvent := func(epoch string) abci.Event {
		return abci.Event{Type: minertypes.EventTypeEpochStart, Attributes: []abci.EventAttribute{
			{Key: minertypes.AttributeKeyEpoch, Value: epoch},
			{Key: minertypes.AttributeKeySeed, Value: strings.Repeat("ab", 32)},
			{Key: minertypes.AttributeKeyThreshold, Value: strings.Repeat("ff", 32)},
		}}
	}
	mint := abci.Event{Type: licensetypes.EventTypeMintLicense, Attributes: []abci.EventAttribute{
		{Key: licensetypes.AttributeKeyTo, Value: c.address.String()},
		{Key: licensetypes.AttributeKeyID, Value: "9"},
	}}

	serverErr := make(chan error, 1)
	var blockRequests atomic.Int32
	var subscriptions atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpctypes.RPCRequest
		if r.URL.Path != "/websocket" {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			var response rpctypes.RPCResponse
			switch req.Method {
			case "status":
				response = rpctypes.NewRPCSuccessResponse(req.ID, &ctypes.ResultStatus{
					NodeInfo: p2p.DefaultNodeInfo{Network: chainID},
					SyncInfo: ctypes.SyncInfo{LatestBlockHeight: tipHeight, LatestBlockTime: tipTime},
				})
			case "block_results":
				attempt := blockRequests.Add(1)
				if rebuild {
					http.Error(w, "unexpected historical block request", http.StatusBadRequest)
					return
				}
				if failFirstRequest && attempt == 1 {
					response = rpctypes.RPCInternalError(req.ID, fmt.Errorf("temporarily unavailable"))
					break
				}
				response = rpctypes.NewRPCSuccessResponse(req.ID, &ctypes.ResultBlockResults{
					Height: firstHeight + 1, TxsResults: []*abci.ExecTxResult{{Events: []abci.Event{mint}}},
				})
			default:
				http.Error(w, req.Method, http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(response)
			return
		}
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			serverErr <- err
			return
		}
		defer conn.Close()
		if err := conn.ReadJSON(&req); err != nil {
			serverErr <- err
			return
		}
		subscriptions.Add(1)
		updates := []cmttypes.EventDataNewBlock{
			{
				Block:               &cmttypes.Block{Header: cmttypes.Header{ChainID: chainID, Height: firstHeight, Time: baseTime}},
				ResultFinalizeBlock: abci.ResponseFinalizeBlock{Events: []abci.Event{epochEvent("100")}},
			},
			{Block: &cmttypes.Block{Header: cmttypes.Header{ChainID: chainID, Height: tipHeight, Time: tipTime}}},
		}
		if rebuild {
			updates[1].ResultFinalizeBlock.Events = []abci.Event{epochEvent("101")}
		}
		for _, block := range updates {
			event := &ctypes.ResultEvent{Query: blockQuery, Data: block}
			if err := conn.WriteJSON(rpctypes.NewRPCSuccessResponse(req.ID, event)); err != nil {
				serverErr <- err
				return
			}
		}
		_, _, _ = conn.ReadMessage()
	}))
	defer server.Close()
	c.rpcEndpoints = []string{server.URL}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	actualTip, err := c.LatestBlockTime(ctx)
	require.NoError(t, err)
	require.Equal(t, tipTime, actualTip)

	type snapshot struct {
		blockTime time.Time
		licenses  []uint64
	}
	published := make(chan snapshot, 1)
	done := make(chan error, 1)
	go func() {
		done <- c.MonitorMiningEpochs(ctx, true, func(_ *minertypes.QueryEpochResponse, blockTime time.Time, ids []uint64) {
			if blockTime.Equal(tipTime) {
				select {
				case published <- snapshot{blockTime, ids}:
				case <-ctx.Done():
				}
			}
		})
	}()
	select {
	case got := <-published:
		require.Equal(t, tipTime, got.blockTime)
		require.ElementsMatch(t, wantLicenses, got.licenses)
	case err := <-serverErr:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal("recovered license was never published")
	}
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	require.EqualValues(t, 1, subscriptions.Load(), "the cache should recover without reconnecting")
	if rebuild {
		require.Zero(t, blockRequests.Load())
		require.Contains(t, query.heights, fmt.Sprint(tipHeight))
	} else if failFirstRequest {
		require.EqualValues(t, 2, blockRequests.Load())
	} else {
		require.EqualValues(t, 1, blockRequests.Load())
	}
}
