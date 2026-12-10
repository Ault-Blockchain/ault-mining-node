package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHealthCheckerCachesResult(t *testing.T) {
	var calls atomic.Int32
	h := &healthChecker{
		check: func(context.Context) ChainReady {
			calls.Add(1)
			return ChainReady{OK: true, Epoch: 7}
		},
		ttl: time.Second,
	}

	for i := 0; i < 10; i++ {
		res := h.get()
		assert.True(t, res.OK)
		assert.Equal(t, uint64(7), res.Epoch)
	}
	assert.Equal(t, int32(1), calls.Load())

	// Expire the cache.
	h.mu.Lock()
	h.checkedAt = time.Now().Add(-2 * time.Second)
	h.mu.Unlock()
	h.get()
	assert.Equal(t, int32(2), calls.Load())
}

func TestHealthCheckerSharesInFlightCheck(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	h := &healthChecker{
		check: func(context.Context) ChainReady {
			calls.Add(1)
			<-release
			return ChainReady{OK: true}
		},
		ttl: time.Minute,
	}

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			assert.True(t, h.get().OK)
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()

	assert.Equal(t, int32(1), calls.Load())
}

func TestCheckRPCHeightClosesIdleConnections(t *testing.T) {
	var mu sync.Mutex
	open := 0
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{"node_info":{"protocol_version":{"p2p":"0","block":"0","app":"0"},"id":"","listen_addr":"","network":"","version":"","channels":"","moniker":"","other":{"tx_index":"","rpc_address":""}},"sync_info":{"latest_block_hash":"","latest_app_hash":"","latest_block_height":"42","latest_block_time":"2024-01-01T00:00:00Z","earliest_block_hash":"","earliest_app_hash":"","earliest_block_height":"0","earliest_block_time":"2024-01-01T00:00:00Z","catching_up":false},"validator_info":{"address":"","pub_key":null,"voting_power":"0"}}}`))
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		mu.Lock()
		defer mu.Unlock()
		switch state {
		case http.StateNew:
			open++
		case http.StateClosed, http.StateHijacked:
			open--
		}
	}
	srv.Start()
	defer srv.Close()

	for i := 0; i < 20; i++ {
		height, err := checkRPCHeight(context.Background(), srv.URL, 2*time.Second)
		require.NoError(t, err)
		assert.Equal(t, int64(42), height)
	}

	assert.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return open == 0
	}, 2*time.Second, 20*time.Millisecond)
}
