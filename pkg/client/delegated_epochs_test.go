package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	rpctypes "github.com/cometbft/cometbft/rpc/jsonrpc/types"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

type delegatedBlockLicenseQuery struct {
	minertypes.QueryClient
}

func (delegatedBlockLicenseQuery) DelegatedLicenses(context.Context, *minertypes.QueryDelegatedLicensesRequest, ...grpc.CallOption) (*minertypes.QueryDelegatedLicensesResponse, error) {
	return &minertypes.QueryDelegatedLicensesResponse{LicenseIds: []uint64{7}}, nil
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
		done <- c.MonitorDelegatedEpochs(ctx, func(info *minertypes.QueryEpochResponse, ids []uint64) {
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
