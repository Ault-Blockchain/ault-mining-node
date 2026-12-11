package client

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	cmthttp "github.com/cometbft/cometbft/rpc/client/http"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	jsonrpcclient "github.com/cometbft/cometbft/rpc/jsonrpc/client"
	rpctypes "github.com/cometbft/cometbft/rpc/jsonrpc/types"
	"github.com/gorilla/websocket"
)

const (
	blockSubscriptionTimeout = 5 * time.Second
	newBlockQuery            = "tm.event='NewBlock'"
)

type rpcBlockTip struct {
	height int64
	time   time.Time
}

// LatestBlockTime returns the timestamp of the highest committed block reported by synced RPC nodes.
func (c *ChainClient) LatestBlockTime(ctx context.Context) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tips := make(chan rpcBlockTip, len(c.rpcEndpoints))
	for _, endpoint := range c.rpcEndpoints {
		go func() { tips <- c.syncedRPCTip(ctx, endpoint) }()
	}

	var highest rpcBlockTip
collect:
	for range c.rpcEndpoints {
		select {
		case tip := <-tips:
			if tip.height > highest.height {
				highest = tip
			}
		case <-ctx.Done():
			break collect
		}
	}
	if highest.height == 0 {
		return time.Time{}, fmt.Errorf("no synced RPC endpoint reported the chain tip")
	}
	return highest.time, nil
}

func (c *ChainClient) syncedRPCTip(ctx context.Context, endpoint string) rpcBlockTip {
	httpClient, err := jsonrpcclient.DefaultHTTPClient(endpoint)
	if err != nil {
		return rpcBlockTip{}
	}
	defer httpClient.CloseIdleConnections()
	rpc, err := cmthttp.NewWithClient(endpoint, "/websocket", httpClient)
	if err != nil {
		return rpcBlockTip{}
	}
	status, err := rpc.Status(ctx)
	if err != nil || status == nil || status.NodeInfo.Network != c.chainID || status.SyncInfo.CatchingUp || status.SyncInfo.LatestBlockTime.IsZero() {
		return rpcBlockTip{}
	}
	return rpcBlockTip{height: status.SyncInfo.LatestBlockHeight, time: status.SyncInfo.LatestBlockTime}
}

func dialBlockSubscription(ctx context.Context, endpoint string) (*websocket.Conn, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}

	dialer := websocket.Dialer{HandshakeTimeout: blockSubscriptionTimeout, Proxy: http.ProxyFromEnvironment}
	switch u.Scheme {
	case "tcp", "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "unix":
		socket := u.Host + u.Path
		dialer.Proxy = nil
		dialer.NetDialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}
		u.Scheme, u.Host, u.Path, u.RawPath = "ws", "localhost", "", ""
	}

	header := make(http.Header)
	if u.User != nil {
		password, _ := u.User.Password()
		request := http.Request{Header: header}
		request.SetBasicAuth(u.User.Username(), password)
		u.User = nil
	}

	conn, _, err := dialer.DialContext(ctx, u.JoinPath("websocket").String(), header)
	return conn, err
}

func receiveBlockEvents(conn *websocket.Conn, events chan<- ctypes.ResultEvent) error {
	request, err := rpctypes.MapToRequest(rpctypes.JSONRPCIntID(1), "subscribe", map[string]interface{}{"query": newBlockQuery})
	if err != nil {
		return err
	}
	if err := conn.SetWriteDeadline(time.Now().Add(blockSubscriptionTimeout)); err != nil {
		return err
	}
	if err := conn.WriteJSON(request); err != nil {
		return err
	}

	for {
		var response rpctypes.RPCResponse
		if err := conn.ReadJSON(&response); err != nil {
			return err
		}
		if response.Error != nil {
			return fmt.Errorf("block subscription failed: %s", response.Error)
		}
		var event ctypes.ResultEvent
		if err := cmtjson.Unmarshal(response.Result, &event); err != nil {
			return err
		}
		if event.Query != newBlockQuery {
			continue
		}
		select {
		case events <- event:
		default:
			// The block monitor backfills gaps when its event buffer is full.
		}
	}
}
