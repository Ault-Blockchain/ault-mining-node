// Package client provides blockchain client functionality for the miner.
// It handles chain interactions including queries, transactions, and account management.
package client

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"

	cmthttp "github.com/cometbft/cometbft/rpc/client/http"

	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	signingtypes "github.com/cosmos/cosmos-sdk/types/tx/signing"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	authtx "github.com/cosmos/cosmos-sdk/x/auth/tx"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	cryptocodec "github.com/cosmos/evm/crypto/codec"
	"github.com/cosmos/evm/crypto/ethsecp256k1"

	"github.com/Ault-Blockchain/ault-miner-node/internal/config"
	accountxtypes "github.com/Ault-Blockchain/ault/v2/x/accountx/types"
	agenttypes "github.com/Ault-Blockchain/ault/v2/x/agent/types"
	licensetypes "github.com/Ault-Blockchain/ault/v2/x/license/types"
	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

const (
	rpcMaxRetries = 3
	rpcRetryDelay = 500 * time.Millisecond
)

// NewChainClient creates a new chain client with connection management.
// It signs with MINER_OPERATOR_KEY and mines for MINER_OPERATOR_ADDRESS when set.
func NewChainClient() (*ChainClient, error) {
	cfg := config.Get()
	if cfg.OperatorKey == "" {
		return nil, fmt.Errorf("MINER_OPERATOR_KEY environment variable is required")
	}
	return NewChainClientWithKey(cfg.OperatorKey, cfg.OperatorAddress)
}

// NewChainClientWithKey creates a chain client that signs with signingKeyHex.
// If operatorAddr names another account, the key is used as that operator's
// mining agent; if it is empty, the key's own address is the operator.
func NewChainClientWithKey(signingKeyHex, operatorAddr string) (*ChainClient, error) {
	cfg := config.Get()
	grpcEndpoints, err := parseGRPCEndpoints(cfg.GRPCEndpoint, cfg.GRPCRequireTLS)
	if err != nil {
		return nil, err
	}
	rpcEndpoints, err := parseRPCEndpoints(cfg.RPCEndpoint)
	if err != nil {
		return nil, err
	}

	if signingKeyHex == "" {
		return nil, fmt.Errorf("signing key (%s) is required", config.EnvOperatorKey)
	}

	privKeyBytes, err := hex.DecodeString(signingKeyHex)
	if err != nil {
		return nil, fmt.Errorf("invalid signing key (%s) hex: %w", config.EnvOperatorKey, err)
	}

	privKey := &ethsecp256k1.PrivKey{Key: privKeyBytes}
	address, agentAddress, err := resolveSigner(sdk.AccAddress(privKey.PubKey().Address()), operatorAddr)
	if err != nil {
		return nil, err
	}

	// Create interface registry and codec for protobuf handling
	interfaceRegistry := codectypes.NewInterfaceRegistry()
	minertypes.RegisterInterfaces(interfaceRegistry)
	licensetypes.RegisterInterfaces(interfaceRegistry)
	agenttypes.RegisterInterfaces(interfaceRegistry)
	authtypes.RegisterInterfaces(interfaceRegistry)
	cryptocodec.RegisterInterfaces(interfaceRegistry)
	protoCodec := codec.NewProtoCodec(interfaceRegistry)

	// Tx config for building/signing transactions
	txCfg := authtx.NewTxConfig(protoCodec, authtx.DefaultSignModes)

	conn, err := newGRPCConn(grpcEndpoints[0], protoCodec)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to gRPC: %w", err)
	}

	client := &ChainClient{
		grpcConn:          conn,
		queryClient:       minertypes.NewQueryClient(conn),
		licenseClient:     licensetypes.NewQueryClient(conn),
		authClient:        authtypes.NewQueryClient(conn),
		accountxClient:    accountxtypes.NewQueryClient(conn),
		agentClient:       agenttypes.NewQueryClient(conn),
		txClient:          txtypes.NewServiceClient(conn),
		grpcEndpoints:     grpcEndpoints,
		rpcEndpoints:      rpcEndpoints,
		epochQueryConns:   make(map[grpcEndpointConfig]*grpc.ClientConn),
		epochQueryClients: make(map[grpcEndpointConfig]minertypes.QueryClient),
		chainID:           cfg.ChainID,
		queryTimeout:      cfg.QueryTimeout,
		privKey:           privKey,
		address:           address,
		agentAddress:      agentAddress,
		interfaceRegistry: interfaceRegistry,
		protoCodec:        protoCodec,
		txConfig:          txCfg,
	}

	log.Printf("Operator address: %s", address.String())
	if client.UsesMiningAgent() {
		log.Printf("Mining agent address: %s (pubkey %s) signs work submissions for the operator", agentAddress.String(), client.signingPubKeyHex())
	}

	// Discover chain ID from node status
	if nid, err := client.discoverChainID(); err == nil && nid != "" {
		log.Printf("Discovered chain ID: %s", nid)
		client.chainID = nid
	}

	return client, nil
}

func (c *ChainClient) miningQueryTimeout() time.Duration {
	if c.queryTimeout > 0 {
		return c.queryTimeout
	}
	return config.DefaultChainQueryTimeout
}

// resolveSigner returns the operator address and, in mining agent mode, the
// signing key's address. An empty operatorAddr or the key's own address keeps
// the legacy mode in which the key is the operator's.
func resolveSigner(keyAddress sdk.AccAddress, operatorAddr string) (operator, agent sdk.AccAddress, err error) {
	if operatorAddr == "" {
		return keyAddress, nil, nil
	}
	operator, err = sdk.AccAddressFromBech32(operatorAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid %s: %w", config.EnvOperatorAddress, err)
	}
	if operator.Equals(keyAddress) {
		return operator, nil, nil
	}
	return operator, keyAddress, nil
}

// GetOwnerAddress returns the operator (miner) address used in messages and queries.
func (c *ChainClient) GetOwnerAddress() (sdk.AccAddress, error) {
	return c.address, nil
}

// UsesMiningAgent reports whether a mining agent key signs for the operator.
func (c *ChainClient) UsesMiningAgent() bool {
	return c.agentAddress != nil
}

// signingPubKeyHex returns the compressed secp256k1 public key of the signing key.
func (c *ChainClient) signingPubKeyHex() string {
	return hex.EncodeToString(c.privKey.PubKey().Bytes())
}

// miningAgentApproveCommand returns the aultd command the operator runs to
// approve the signing key as its mining agent.
func (c *ChainClient) miningAgentApproveCommand() string {
	return fmt.Sprintf("aultd tx agent approve %s --mining --from <operator-key> --chain-id %s", c.signingPubKeyHex(), c.chainID)
}

// VRFKeyRegistrationHint tells the user how to register vrfPubkey for the operator.
// In mining agent mode the operator's own key must sign the registration.
func (c *ChainClient) VRFKeyRegistrationHint(vrfPubkey []byte) string {
	if !c.UsesMiningAgent() {
		return "Run: ./aultmined set-key"
	}
	return fmt.Sprintf("Register it with the operator key, not on the mining host: aultd tx miner set-owner-vrf-key %x --auto-pop --query-nonce --from <operator-key> --chain-id %s", vrfPubkey, c.chainID)
}

// Close closes the gRPC connection
func (c *ChainClient) Close() {
	c.endpointMu.Lock()
	if c.grpcConn != nil {
		_ = c.grpcConn.Close()
	}
	// Release endpointMu before acquiring epochMu to keep lock ordering simple.
	c.endpointMu.Unlock()

	c.epochMu.Lock()
	defer c.epochMu.Unlock()
	c.closed = true
	for endpoint, conn := range c.epochQueryConns {
		if conn != nil {
			_ = conn.Close()
		}
		delete(c.epochQueryConns, endpoint)
		delete(c.epochQueryClients, endpoint)
	}
}

// GetChainID returns the chain ID
func (c *ChainClient) GetChainID() string {
	return c.chainID
}

// signTx signs the transaction using the private key
func (c *ChainClient) signTx(builder authtx.ExtensionOptionsTxBuilder, sequence uint64) error {
	pubKey := c.privKey.PubKey()

	// Set empty signature first to get the sign bytes
	sig := signingtypes.SignatureV2{
		PubKey: pubKey,
		Data: &signingtypes.SingleSignatureData{
			SignMode:  signingtypes.SignMode_SIGN_MODE_DIRECT,
			Signature: nil,
		},
		Sequence: sequence,
	}
	if err := builder.SetSignatures(sig); err != nil {
		return fmt.Errorf("failed to set empty signature: %w", err)
	}

	// Get sign bytes
	signerData := authsigning.SignerData{
		ChainID:       c.chainID,
		AccountNumber: c.accNum,
		Sequence:      sequence,
		PubKey:        pubKey,
		Address:       sdk.AccAddress(pubKey.Address()).String(),
	}
	log.Printf("Signing with chainID=%s accNum=%d seq=%d", c.chainID, c.accNum, sequence)

	signBytes, err := authsigning.GetSignBytesAdapter(
		context.Background(),
		c.txConfig.SignModeHandler(),
		signingtypes.SignMode_SIGN_MODE_DIRECT,
		signerData,
		builder.GetTx(),
	)
	if err != nil {
		return fmt.Errorf("failed to get sign bytes: %w", err)
	}

	// Sign with private key
	signature, err := c.privKey.Sign(signBytes)
	if err != nil {
		return fmt.Errorf("failed to sign: %w", err)
	}

	// Set the actual signature
	sig = signingtypes.SignatureV2{
		PubKey: pubKey,
		Data: &signingtypes.SingleSignatureData{
			SignMode:  signingtypes.SignMode_SIGN_MODE_DIRECT,
			Signature: signature,
		},
		Sequence: sequence,
	}
	return builder.SetSignatures(sig)
}

// waitForTxConfirmation waits for a transaction to be included in a block
func (c *ChainClient) waitForTxConfirmation(ctx context.Context, txHash string, sequence uint64) error {
	const (
		pollInterval = 3 * time.Second
		maxAttempts  = 10 // 30s / 3s = 10
	)

	for i := range maxAttempts {
		resp, err := c.txClient.GetTx(ctx, &txtypes.GetTxRequest{Hash: txHash})
		if err == nil && resp != nil && resp.TxResponse != nil {
			if resp.TxResponse.Code == 0 {
				return nil
			}
			return fmt.Errorf("transaction failed with code %d: %s", resp.TxResponse.Code, resp.TxResponse.RawLog)
		}

		if i < maxAttempts-1 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(pollInterval):
			}
		}
	}
	// Agent txs are unordered and leave the operator's sequence unchanged.
	if !c.UsesMiningAgent() {
		if account, err := c.getAccount(ctx, c.address); err == nil && account.GetSequence() > sequence {
			return fmt.Errorf("sequence mismatch (expected %d, got %d): transaction %s was not confirmed", account.GetSequence(), sequence, txHash)
		}
	}
	return fmt.Errorf("transaction not confirmed after %d seconds", maxAttempts*int(pollInterval.Seconds()))
}

// discoverChainID queries the node for the chain ID
func (c *ChainClient) discoverChainID() (string, error) {
	var lastErr error
	for _, endpoint := range c.rpcEndpoints {
		cli, err := cmthttp.New(endpoint, "/websocket")
		if err != nil {
			lastErr = err
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		status, err := cli.Status(ctx)
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		return status.NodeInfo.Network, nil
	}
	return "", fmt.Errorf("all RPC endpoints failed: %w", lastErr)
}

// refreshAccountSequence refreshes account number and sequence from chain
func (c *ChainClient) refreshAccountSequence(ctx context.Context, addr sdk.AccAddress, force bool) error {
	if !force && c.seqInit && time.Since(c.lastSeqSync) < 400*time.Millisecond {
		return nil
	}

	accI, err := c.getAccount(ctx, addr)
	if err != nil {
		return err
	}
	onChainAccNum := accI.GetAccountNumber()
	onChainSeq := accI.GetSequence()
	log.Printf("Account query: addr=%s accNum=%d seq=%d", addr.String(), onChainAccNum, onChainSeq)

	if !c.seqInit || force {
		c.accNum = onChainAccNum
		c.nextSeq = onChainSeq
		c.seqInit = true
	} else {
		c.accNum = onChainAccNum
		if c.nextSeq < onChainSeq {
			c.nextSeq = onChainSeq
		}
	}
	c.lastSeqSync = time.Now()
	return nil
}

// Per-msg-type fallback constants mirroring the ault miner module's Min*
// values. Used only when the chain's accountx Query/FeeFreeGasLimits RPC
// fails; keep them in sync with the chain — the fee-free ante check requires
// gas ∈ [minGas, minGas * FeeFreeMaxGasMultiplier / 100], so a wrong value
// here means the tx is rejected before entering the mempool.
// Submit-work values follow ault v3 (76k + 27.5k*n), which also falls inside
// the v2.2.0 window (72k + 27k*n, up to 1.2x).
const (
	fallbackMinGasBaseSubmitWork      = uint64(76_000)
	fallbackMinGasPerSubmitWork       = uint64(27_500)
	fallbackMinGasBaseDelegateMining  = uint64(82_000)
	fallbackMinGasPerDelegateMining   = uint64(10_000)
	fallbackMinGasLimitSetOwnerVrfKey = uint64(90_000)
)

// feeFreeFallback returns the per-msg-type fallback fee-free gas config,
// keyed by msg type URL. Structure mirrors accountx keeper's registrations.
var feeFreeFallback = map[string]feeFreeGasLimit{
	sdk.MsgTypeURL(&minertypes.MsgSubmitWork{}):             {base: fallbackMinGasBaseSubmitWork + fallbackMinGasPerSubmitWork, perUnit: 0},
	sdk.MsgTypeURL(&minertypes.MsgBatchSubmitWork{}):        {base: fallbackMinGasBaseSubmitWork, perUnit: fallbackMinGasPerSubmitWork},
	sdk.MsgTypeURL(&minertypes.MsgDelegateMining{}):         {base: fallbackMinGasBaseDelegateMining, perUnit: fallbackMinGasPerDelegateMining},
	sdk.MsgTypeURL(&minertypes.MsgRedelegateMining{}):       {base: fallbackMinGasBaseDelegateMining, perUnit: fallbackMinGasPerDelegateMining},
	sdk.MsgTypeURL(&minertypes.MsgCancelMiningDelegation{}): {base: fallbackMinGasBaseDelegateMining, perUnit: fallbackMinGasPerDelegateMining},
	sdk.MsgTypeURL(&minertypes.MsgSetOwnerVrfKey{}):         {base: fallbackMinGasLimitSetOwnerVrfKey, perUnit: 0},
}

// feeFreeMinGasOrDefault returns the per-msg-type min gas for a fee-free tx,
// computed as base + perUnit * unitCount. Falls back to the per-msg-type
// values in feeFreeFallback if the chain query fails or the msg type is not
// registered on chain.
func (c *ChainClient) feeFreeMinGasOrDefault(ctx context.Context, msg sdk.Msg, unitCount uint64) uint64 {
	msgURL := sdk.MsgTypeURL(msg)
	if limits, err := c.getFeeFreeGasLimits(ctx); err == nil {
		if lim, ok := limits[msgURL]; ok {
			if gas := lim.base + lim.perUnit*unitCount; gas > 0 {
				return gas
			}
		}
	}
	if lim, ok := feeFreeFallback[msgURL]; ok {
		if gas := lim.base + lim.perUnit*unitCount; gas > 0 {
			return gas
		}
	}
	// Last-resort fallback for an unknown msg type: enough to cover a single
	// submit-work-sized op without tripping the max gas ceiling.
	return fallbackMinGasBaseSubmitWork + fallbackMinGasPerSubmitWork*unitCount
}

// detectDelivered checks whether a tx with the given hash is already indexed
func (c *ChainClient) detectDelivered(ctx context.Context, txHash string) (bool, error) {
	if txHash == "" {
		return false, nil
	}
	resp, err := c.txClient.GetTx(ctx, &txtypes.GetTxRequest{Hash: txHash})
	if err != nil {
		return false, nil
	}
	if resp != nil && resp.TxResponse != nil {
		return resp.TxResponse.Code == 0, nil
	}
	return false, nil
}

var (
	seqMismatchRe1 = regexp.MustCompile(`account sequence mismatch, expected (\d+), got (\d+)`)
	seqMismatchRe2 = regexp.MustCompile(`wrong sequence.*expected (\d+), got (\d+)`)
	seqMismatchRe3 = regexp.MustCompile(`incorrect account sequence.*expected (\d+), got (\d+)`)
)

type grpcEndpointConfig struct {
	endpoint   string
	useTLS     bool
	serverName string
}

func newGRPCConn(endpoint grpcEndpointConfig, protoCodec *codec.ProtoCodec) (*grpc.ClientConn, error) {
	var transportCreds credentials.TransportCredentials
	if endpoint.useTLS {
		transportCreds = credentials.NewTLS(&tls.Config{ServerName: endpoint.serverName})
	} else {
		transportCreds = insecure.NewCredentials()
	}

	return grpc.NewClient(
		endpoint.endpoint,
		grpc.WithTransportCredentials(transportCreds),
		grpc.WithDefaultCallOptions(
			grpc.ForceCodec(protoCodec.GRPCCodec()),
			grpc.MaxCallRecvMsgSize(10*1024*1024),
		),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                10 * time.Second,
			Timeout:             3 * time.Second,
			PermitWithoutStream: true,
		}),
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff: backoff.Config{
				BaseDelay:  1.0 * time.Second,
				Multiplier: 1.5,
				Jitter:     0.2,
				MaxDelay:   10 * time.Second,
			},
			MinConnectTimeout: 5 * time.Second,
		}),
	)
}

// healthCheckCodec is reused across CheckGRPCEpoch calls.
var healthCheckCodec = codec.NewProtoCodec(codectypes.NewInterfaceRegistry())

// CheckGRPCEpoch returns the current epoch from the first configured gRPC
// endpoint that answers, using the chain client's endpoint and transport rules.
// It opens short-lived connections and is intended for health checks.
func CheckGRPCEpoch(ctx context.Context, perTry time.Duration) (uint64, error) {
	cfg := config.Get()
	endpoints, err := parseGRPCEndpoints(cfg.GRPCEndpoint, cfg.GRPCRequireTLS)
	if err != nil {
		return 0, err
	}
	var lastErr error
	for _, endpoint := range endpoints {
		conn, err := newGRPCConn(endpoint, healthCheckCodec)
		if err != nil {
			lastErr = fmt.Errorf("%s: %w", endpoint.endpoint, err)
			continue
		}
		qctx, cancel := context.WithTimeout(ctx, perTry)
		resp, err := queryEpoch(qctx, minertypes.NewQueryClient(conn))
		cancel()
		_ = conn.Close()
		if err != nil {
			lastErr = fmt.Errorf("%s: %w", endpoint.endpoint, err)
			continue
		}
		return resp.Epoch, nil
	}
	return 0, lastErr
}

func (c *ChainClient) switchToNextGRPCEndpoint() bool {
	c.endpointMu.Lock()
	defer c.endpointMu.Unlock()

	if len(c.grpcEndpoints) <= 1 {
		return false
	}

	var lastErr error
	for offset := 1; offset < len(c.grpcEndpoints); offset++ {
		next := c.grpcEndpoints[offset]
		conn, err := newGRPCConn(next, c.protoCodec)
		if err != nil {
			lastErr = err
			continue
		}

		oldConn := c.grpcConn
		oldEndpoint := c.grpcEndpoints[0].endpoint
		c.grpcConn = conn
		c.queryClient = minertypes.NewQueryClient(conn)
		c.licenseClient = licensetypes.NewQueryClient(conn)
		c.authClient = authtypes.NewQueryClient(conn)
		c.accountxClient = accountxtypes.NewQueryClient(conn)
		c.agentClient = agenttypes.NewQueryClient(conn)
		c.txClient = txtypes.NewServiceClient(conn)
		c.grpcEndpoints = append(c.grpcEndpoints[offset:], c.grpcEndpoints[:offset]...)
		log.Printf("switching gRPC endpoint from %s to %s", oldEndpoint, next.endpoint)
		if oldConn != nil {
			_ = oldConn.Close()
		}
		return true
	}

	if lastErr != nil {
		log.Printf("failed to create fallback gRPC connection: %v", lastErr)
	}
	return false
}

func parseSequenceMismatch(raw string) (expected, got uint64, ok bool) {
	if m := seqMismatchRe1.FindStringSubmatch(raw); len(m) == 3 {
		exp, _ := strconv.ParseUint(m[1], 10, 64)
		g, _ := strconv.ParseUint(m[2], 10, 64)
		return exp, g, true
	}
	if m := seqMismatchRe2.FindStringSubmatch(strings.ToLower(raw)); len(m) == 3 {
		exp, _ := strconv.ParseUint(m[1], 10, 64)
		g, _ := strconv.ParseUint(m[2], 10, 64)
		return exp, g, true
	}
	if m := seqMismatchRe3.FindStringSubmatch(strings.ToLower(raw)); len(m) == 3 {
		exp, _ := strconv.ParseUint(m[1], 10, 64)
		g, _ := strconv.ParseUint(m[2], 10, 64)
		return exp, g, true
	}
	return 0, 0, false
}

func isDuplicateTx(raw string) bool {
	s := strings.ToLower(raw)
	return strings.Contains(s, "already in cache") || strings.Contains(s, "already exists") || strings.Contains(s, "duplicate")
}

// isChainDuplicateSubmission matches x/miner's ErrDuplicateSubmission — a
// permanent chain rejection where the credit is already recorded. Distinct
// from isDuplicateTx, which matches CometBFT mempool duplicates that should
// wait for confirmation.
func isChainDuplicateSubmission(raw string) bool {
	return strings.Contains(raw, "duplicate work submission")
}

func isOutOfGas(raw string) bool {
	s := strings.ToLower(raw)
	return strings.Contains(s, "out of gas") || strings.Contains(s, "insufficient gas")
}

// isTxInMempoolCache matches the SDK response for a tx already in the node's
// mempool cache, which has no raw log.
func isTxInMempoolCache(resp *sdk.TxResponse) bool {
	return resp.Code == sdkerrors.ErrTxInMempoolCache.ABCICode() && resp.Codespace == sdkerrors.ErrTxInMempoolCache.Codespace()
}

// isAgentTxExpired matches the CheckTx rejection of an unordered tx whose
// timeout_timestamp is before the latest block time (x/auth or x/agent ante).
func isAgentTxExpired(raw string) bool {
	return strings.Contains(raw, "timeout timestamp:") || strings.Contains(raw, "timeout_timestamp that has already passed")
}

// isPermanentAgentRejection matches x/agent ante rejections that resending
// cannot fix: the key is not the operator's mining agent, the operator account
// is not opened, or the host clock is too far from the block time.
func isPermanentAgentRejection(raw string) bool {
	for _, s := range []string{
		"agent not found",
		"not allowed for agent tx",
		"cannot sign msg type",
		"master account is not opened",
		"unordered tx ttl exceeds",
	} {
		if strings.Contains(raw, s) {
			return true
		}
	}
	return isAgentTxExpired(raw)
}

// isUnorderedNonceReplay matches x/agent's ErrAgentNonceUsed. Agent tx timeouts
// are unique per operator to the nanosecond, so the nonce belongs to an
// identical copy of the tx that the chain already accepted.
func isUnorderedNonceReplay(raw string) bool {
	return strings.Contains(raw, "unordered nonce already used")
}

// parseGRPCEndpoints parses the comma-separated CHAIN_GRPC list. With requireTLS,
// every endpoint uses TLS and plaintext schemes are rejected.
func parseGRPCEndpoints(raw string, requireTLS bool) ([]grpcEndpointConfig, error) {
	parts := splitEndpointList(raw)
	endpoints := make([]grpcEndpointConfig, 0, len(parts))
	for _, part := range parts {
		endpoint, useTLS, serverName, err := normalizeGRPCEndpoint(part, requireTLS)
		if err != nil {
			return nil, err
		}
		endpoints = append(endpoints, grpcEndpointConfig{
			endpoint:   endpoint,
			useTLS:     useTLS,
			serverName: serverName,
		})
	}
	if len(endpoints) == 0 {
		return nil, fmt.Errorf("gRPC endpoint is empty")
	}
	return endpoints, nil
}

func parseRPCEndpoints(raw string) ([]string, error) {
	parts := splitEndpointList(raw)
	if len(parts) == 0 {
		return nil, fmt.Errorf("RPC endpoint is empty")
	}
	return parts, nil
}

func splitEndpointList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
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

// normalizeGRPCEndpoint parses a CHAIN_GRPC entry and returns host:port plus TLS hints.
func normalizeGRPCEndpoint(raw string, requireTLS bool) (endpoint string, useTLS bool, serverName string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false, "", fmt.Errorf("gRPC endpoint is empty")
	}

	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", false, "", fmt.Errorf("invalid CHAIN_GRPC: %w", err)
		}

		switch strings.ToLower(u.Scheme) {
		case "https", "grpcs":
			useTLS = true
		case "http", "grpc":
			useTLS = false
		default:
			return "", false, "", fmt.Errorf("unsupported CHAIN_GRPC scheme: %s", u.Scheme)
		}
		if requireTLS && !useTLS {
			return "", false, "", fmt.Errorf("CHAIN_GRPC endpoint %s uses a plaintext scheme but %s=true", raw, config.EnvChainGRPCTLS)
		}

		host := u.Host
		if host == "" {
			host = u.Path
		}
		if host == "" {
			return "", false, "", fmt.Errorf("CHAIN_GRPC is missing host")
		}
		if !strings.Contains(host, ":") {
			if useTLS {
				host = host + ":443"
			} else {
				host = host + ":9090"
			}
		}

		serverName = host
		if h, _, err := net.SplitHostPort(host); err == nil {
			serverName = h
		}
		return host, useTLS, serverName, nil
	}

	endpoint = raw
	if !strings.Contains(endpoint, ":") {
		if requireTLS {
			endpoint = endpoint + ":443"
		} else {
			endpoint = endpoint + ":9090"
		}
	}
	serverName = endpoint
	if h, _, err := net.SplitHostPort(endpoint); err == nil {
		serverName = h
	}
	// Infer TLS for port 443 when no scheme is provided
	if requireTLS || strings.HasSuffix(endpoint, ":443") {
		return endpoint, true, serverName, nil
	}
	return endpoint, false, serverName, nil
}
