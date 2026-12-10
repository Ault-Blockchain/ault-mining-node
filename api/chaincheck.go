package api

import (
	"context"
	"strings"
	"sync"
	"time"

	cmthttp "github.com/cometbft/cometbft/rpc/client/http"
	jsonrpcclient "github.com/cometbft/cometbft/rpc/jsonrpc/client"
	"golang.org/x/sync/singleflight"

	"github.com/Ault-Blockchain/ault-miner-node/internal/config"
	"github.com/Ault-Blockchain/ault-miner-node/pkg/client"
)

// healthCacheTTL bounds how often /health can trigger a fresh chain check.
const healthCacheTTL = 5 * time.Second

type ChainReady struct {
	OK     bool   `json:"ok"`
	GRPCOK bool   `json:"grpc_ok"`
	RPCOK  bool   `json:"rpc_ok"`
	Height int64  `json:"height"`
	Epoch  uint64 `json:"epoch"`
	Error  string `json:"error,omitempty"`
}

// healthChecker caches the chain check result and shares one in-flight check
// between concurrent callers, so /health stays cheap regardless of request rate.
type healthChecker struct {
	check func(context.Context) ChainReady
	ttl   time.Duration

	group     singleflight.Group
	mu        sync.Mutex
	last      ChainReady
	checkedAt time.Time
}

func (h *healthChecker) cached() (ChainReady, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.checkedAt.IsZero() && time.Since(h.checkedAt) < h.ttl {
		return h.last, true
	}
	return ChainReady{}, false
}

func (h *healthChecker) get() ChainReady {
	if res, ok := h.cached(); ok {
		return res
	}

	v, _, _ := h.group.Do("chain", func() (any, error) {
		// Another caller may have refreshed the cache while we waited.
		if res, ok := h.cached(); ok {
			return res, nil
		}
		// Not tied to any caller's request context: the result is shared.
		res := h.check(context.Background())
		h.mu.Lock()
		h.last, h.checkedAt = res, time.Now()
		h.mu.Unlock()
		return res, nil
	})
	return v.(ChainReady)
}

func checkRpc(ctx context.Context) ChainReady {
	res := ChainReady{}
	cfg := config.Get()
	rpcEndpoints := splitEndpoints(cfg.RPCEndpoint)

	// gRPC epoch check (same endpoint parsing and transport as the chain client)
	if epoch, err := client.CheckGRPCEpoch(ctx, 2*time.Second); err == nil {
		res.GRPCOK = true
		res.Epoch = epoch
	} else {
		res.Error = err.Error()
	}

	// RPC height check
	for _, rpcEndpoint := range rpcEndpoints {
		height, err := checkRPCHeight(ctx, rpcEndpoint, 2*time.Second)
		if err == nil {
			res.RPCOK = true
			res.Height = height
			break
		}
		res.Error = err.Error()
	}

	res.OK = res.GRPCOK && res.RPCOK
	return res
}

// checkRPCHeight queries the node status with a one-shot HTTP client. The
// client's transport keeps idle connections forever, so they are closed
// explicitly to avoid leaking a socket per call.
func checkRPCHeight(ctx context.Context, endpoint string, timeout time.Duration) (int64, error) {
	httpClient, err := jsonrpcclient.DefaultHTTPClient(endpoint)
	if err != nil {
		return 0, err
	}
	defer httpClient.CloseIdleConnections()

	cli, err := cmthttp.NewWithClient(endpoint, "/websocket", httpClient)
	if err != nil {
		return 0, err
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	st, err := cli.Status(rctx)
	if err != nil {
		return 0, err
	}
	return st.SyncInfo.LatestBlockHeight, nil
}

func splitEndpoints(raw string) []string {
	parts := strings.Split(raw, ",")
	endpoints := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			endpoints = append(endpoints, part)
		}
	}
	return endpoints
}
