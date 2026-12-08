package client

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	accountxtypes "github.com/Ault-Blockchain/ault/v2/x/accountx/types"
	licensetypes "github.com/Ault-Blockchain/ault/v2/x/license/types"
	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/query"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
)

// feeFreeGasLimitsTTL is how long the cached fee-free gas limits stay fresh.
// The values only change on chain upgrades, so a short TTL is plenty to pick
// them up automatically without hammering the query on every tx.
const feeFreeGasLimitsTTL = 30 * time.Second

func (c *ChainClient) getAccount(ctx context.Context, addr sdk.AccAddress) (sdk.AccountI, error) {
	resp, err := queryWithEndpointRotation(ctx, c, func() (*authtypes.QueryAccountResponse, error) {
		return c.authClient.Account(ctx, &authtypes.QueryAccountRequest{Address: addr.String()})
	})
	if err != nil {
		return nil, fmt.Errorf("failed to query account: %w", err)
	}
	if resp == nil || resp.Account == nil {
		return nil, fmt.Errorf("empty account response")
	}
	var account sdk.AccountI
	if err := c.interfaceRegistry.UnpackAny(resp.Account, &account); err != nil {
		return nil, fmt.Errorf("failed to unpack account: %w", err)
	}
	return account, nil
}

// EnsureAccountOpened checks the operator's prerequisite for fee-free mining.
func (c *ChainClient) EnsureAccountOpened(ctx context.Context) error {
	resp, err := queryWithEndpointRotation(ctx, c, func() (*accountxtypes.QueryIsOpenedResponse, error) {
		return c.accountxClient.IsOpened(ctx, &accountxtypes.QueryIsOpenedRequest{Address: c.address.String()})
	})
	if err != nil {
		return fmt.Errorf("failed to check whether operator account is opened: %w", err)
	}
	if resp == nil {
		return fmt.Errorf("empty operator account open-state response")
	}
	if !resp.Opened {
		return fmt.Errorf("operator account is not opened for fee-free transactions: run aultd tx accountx open-account %s <fee-denom> --from <funded-wallet> --chain-id %s --node <rpc-endpoint>; query accountx params for the opening fee", c.address.String(), c.chainID)
	}
	return nil
}

// queryWithEndpointRotation retries fn on the current gRPC endpoint and
// rotates to the next endpoint when all retries fail.
func queryWithEndpointRotation[T any](ctx context.Context, c *ChainClient, fn func() (T, error)) (T, error) {
	var zero T
	var lastErr error
	for range len(c.grpcEndpoints) {
		for range rpcMaxRetries {
			resp, err := fn()
			if err == nil {
				return resp, nil
			}
			lastErr = err
			if ctx.Err() != nil {
				return zero, err
			}
			time.Sleep(rpcRetryDelay)
		}
		if !c.switchToNextGRPCEndpoint() {
			break
		}
	}
	return zero, lastErr
}

// getFeeFreeGasLimits returns the chain's fee-free min gas settings keyed by
// msg type URL. The result is cached for feeFreeGasLimitsTTL.
func (c *ChainClient) getFeeFreeGasLimits(ctx context.Context) (map[string]feeFreeGasLimit, error) {
	c.gasLimitsMu.Lock()
	if c.gasLimitsCache != nil && time.Since(c.gasLimitsCacheAt) < feeFreeGasLimitsTTL {
		cached := c.gasLimitsCache
		c.gasLimitsMu.Unlock()
		return cached, nil
	}
	c.gasLimitsMu.Unlock()

	resp, err := queryWithEndpointRotation(ctx, c, func() (*accountxtypes.QueryFeeFreeGasLimitsResponse, error) {
		return c.accountxClient.FeeFreeGasLimits(ctx, &accountxtypes.QueryFeeFreeGasLimitsRequest{})
	})
	if err != nil {
		return nil, fmt.Errorf("failed to query fee-free gas limits: %w", err)
	}

	limits := make(map[string]feeFreeGasLimit, len(resp.GasLimits))
	for _, gl := range resp.GasLimits {
		if gl == nil {
			continue
		}
		limits[gl.MsgTypeUrl] = feeFreeGasLimit{base: gl.BaseGasLimit, perUnit: gl.PerUnitGasLimit}
	}

	c.gasLimitsMu.Lock()
	c.gasLimitsCache = limits
	c.gasLimitsCacheAt = time.Now()
	c.gasLimitsMu.Unlock()

	return limits, nil
}

// epochSeedLen is the length of the BLAKE3 epoch seed produced by x/miner.
const epochSeedLen = 32

// queryEpoch queries the current epoch and rejects malformed responses from
// the (untrusted) gRPC endpoint.
func queryEpoch(ctx context.Context, queryClient minertypes.QueryClient) (*minertypes.QueryEpochResponse, error) {
	resp, err := queryClient.Epoch(ctx, &minertypes.QueryEpochRequest{})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, fmt.Errorf("empty epoch response")
	}
	if len(resp.Seed) != epochSeedLen {
		return nil, fmt.Errorf("invalid epoch seed length: got %d, want %d", len(resp.Seed), epochSeedLen)
	}
	return resp, nil
}

// GetCurrentEpoch queries the current epoch from chain
func (c *ChainClient) GetCurrentEpoch(ctx context.Context) (*minertypes.QueryEpochResponse, error) {
	if len(c.grpcEndpoints) > 1 {
		return c.getHighestCurrentEpoch(ctx)
	}

	resp, err := queryWithEndpointRotation(ctx, c, func() (*minertypes.QueryEpochResponse, error) {
		return queryEpoch(ctx, c.queryClient)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to query epoch: %w", err)
	}
	return resp, nil
}

func (c *ChainClient) getHighestCurrentEpoch(ctx context.Context) (*minertypes.QueryEpochResponse, error) {
	c.endpointMu.RLock()
	endpoints := append([]grpcEndpointConfig(nil), c.grpcEndpoints...)
	primaryQueryClient := c.queryClient
	c.endpointMu.RUnlock()

	type epochResult struct {
		resp *minertypes.QueryEpochResponse
		err  error
	}

	results := make(chan epochResult, len(endpoints))
	var wg sync.WaitGroup

	for i, endpoint := range endpoints {
		wg.Add(1)
		go func(i int, endpoint grpcEndpointConfig) {
			defer wg.Done()

			queryClient := primaryQueryClient
			if i > 0 {
				var err error
				queryClient, err = c.getEpochQueryClient(endpoint)
				if err != nil {
					results <- epochResult{err: err}
					return
				}
			}

			resp, err := queryEpochWithRetries(ctx, queryClient)
			results <- epochResult{resp: resp, err: err}
		}(i, endpoint)
	}

	go func() {
		wg.Wait()
		close(results)
	}()

	var highest *minertypes.QueryEpochResponse
	var queryErrs []error

	for result := range results {
		if result.err != nil {
			queryErrs = append(queryErrs, result.err)
			continue
		}
		if highest == nil || result.resp.Epoch > highest.Epoch {
			highest = result.resp
		}
	}

	if highest != nil {
		return highest, nil
	}
	if err := errors.Join(queryErrs...); err != nil {
		return nil, fmt.Errorf("failed to query epoch: %w", err)
	}
	return nil, fmt.Errorf("failed to query epoch")
}

func (c *ChainClient) getEpochQueryClient(endpoint grpcEndpointConfig) (minertypes.QueryClient, error) {
	c.epochMu.Lock()
	defer c.epochMu.Unlock()

	if c.closed {
		return nil, fmt.Errorf("chain client is closed")
	}

	if queryClient := c.epochQueryClients[endpoint]; queryClient != nil {
		return queryClient, nil
	}

	conn, err := newGRPCConn(endpoint, c.protoCodec)
	if err != nil {
		return nil, err
	}

	queryClient := minertypes.NewQueryClient(conn)
	c.epochQueryConns[endpoint] = conn
	c.epochQueryClients[endpoint] = queryClient
	return queryClient, nil
}

func queryEpochWithRetries(ctx context.Context, queryClient minertypes.QueryClient) (*minertypes.QueryEpochResponse, error) {
	var lastErr error
	for range rpcMaxRetries {
		resp, err := queryEpoch(ctx, queryClient)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, fmt.Errorf("failed to query epoch: %w", ctx.Err())
		}
		time.Sleep(rpcRetryDelay)
	}
	return nil, lastErr
}

// GetLicenseMinerInfo queries mining info for a license
func (c *ChainClient) GetLicenseMinerInfo(ctx context.Context, licenseID uint64) (*minertypes.QueryLicenseMinerInfoResponse, error) {
	resp, err := queryWithEndpointRotation(ctx, c, func() (*minertypes.QueryLicenseMinerInfoResponse, error) {
		return c.queryClient.LicenseMinerInfo(ctx, &minertypes.QueryLicenseMinerInfoRequest{LicenseId: licenseID})
	})
	if err != nil {
		return nil, fmt.Errorf("failed to query license info: %w", err)
	}
	return resp, nil
}

// GetParams queries the miner module parameters
func (c *ChainClient) GetParams(ctx context.Context) (*minertypes.Params, error) {
	resp, err := queryWithEndpointRotation(ctx, c, func() (*minertypes.QueryParamsResponse, error) {
		return c.queryClient.Params(ctx, &minertypes.QueryParamsRequest{})
	})
	if err != nil {
		return nil, fmt.Errorf("failed to query params: %w", err)
	}
	return &resp.Params, nil
}

// GetOwnerKeyInfo queries the VRF key info for an owner
func (c *ChainClient) GetOwnerKeyInfo(ctx context.Context, ownerAddr string) (*minertypes.QueryOwnerKeyResponse, error) {
	resp, err := queryWithEndpointRotation(ctx, c, func() (*minertypes.QueryOwnerKeyResponse, error) {
		return c.queryClient.OwnerKey(ctx, &minertypes.QueryOwnerKeyRequest{Owner: ownerAddr})
	})
	if err != nil {
		return nil, fmt.Errorf("failed to query owner key info: %w", err)
	}
	return resp, nil
}

// GetOwnedLicenses queries all license IDs owned by an address (parallel with concurrency limit)
func (c *ChainClient) GetOwnedLicenses(ctx context.Context, ownerAddr string) ([]uint64, error) {
	// First get the balance to know how many licenses to query
	balanceResp, err := queryWithEndpointRotation(ctx, c, func() (*licensetypes.QueryBalanceResponse, error) {
		return c.licenseClient.BalanceOf(ctx, &licensetypes.QueryBalanceRequest{Owner: ownerAddr})
	})
	if err != nil {
		return nil, fmt.Errorf("failed to query license balance: %w", err)
	}

	if balanceResp.Balance == 0 {
		return []uint64{}, nil
	}

	// Query license IDs in parallel (max 10 concurrent)
	type result struct {
		index uint64
		id    uint64
		err   error
	}

	const maxConcurrency = 10
	sem := make(chan struct{}, maxConcurrency)
	resultsChan := make(chan result, balanceResp.Balance)

	var wg sync.WaitGroup
	for i := uint64(0); i < balanceResp.Balance; i++ {
		wg.Add(1)
		go func(idx uint64) {
			defer wg.Done()
			sem <- struct{}{}        // Acquire
			defer func() { <-sem }() // Release

			tokenResp, err := c.licenseClient.TokenOfOwnerByIndex(ctx, &licensetypes.QueryTokenByOwnerIndexRequest{
				Owner: ownerAddr,
				Index: idx,
			})
			if err != nil {
				resultsChan <- result{index: idx, err: err}
				return
			}
			resultsChan <- result{index: idx, id: tokenResp.Id}
		}(i)
	}

	// Close results channel when all goroutines complete
	go func() {
		wg.Wait()
		close(resultsChan)
	}()

	// Collect results
	licenses := make([]uint64, 0, balanceResp.Balance)
	var failedIndices []uint64
	for r := range resultsChan {
		if r.err != nil {
			failedIndices = append(failedIndices, r.index)
			continue
		}
		licenses = append(licenses, r.id)
	}

	if len(failedIndices) > 0 {
		fmt.Printf("      ⚠️  Warning: Failed to query %d licenses at indices: %v\n", len(failedIndices), failedIndices)
	}

	return licenses, nil
}

// GetMiningLicenses selects owned or delegated licenses for the requested mining mode.
func (c *ChainClient) GetMiningLicenses(ctx context.Context, minerAddr string, selfMining bool) ([]uint64, error) {
	if !selfMining {
		return c.GetDelegatedLicenses(ctx, minerAddr)
	}
	owned, err := c.GetOwnedLicenses(ctx, minerAddr)
	if err != nil {
		return nil, err
	}

	licenses := make([]uint64, 0, len(owned))
	seen := make(map[uint64]bool, len(owned))
	var candidates []uint64
	for _, id := range owned {
		if !seen[id] {
			candidates = append(candidates, id)
			seen[id] = true
		}
	}

	eligible, err := queryWithEndpointRotation(ctx, c, func() ([]bool, error) {
		c.endpointMu.RLock()
		queryClient := c.queryClient
		licenseClient := c.licenseClient
		c.endpointMu.RUnlock()
		eligible := make([]bool, len(candidates))
		errs := make([]error, len(candidates))
		sem := make(chan struct{}, 10)
		var wg sync.WaitGroup
		for i, id := range candidates {
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
				case <-ctx.Done():
					errs[i] = ctx.Err()
					return
				}
				defer func() { <-sem }()
				// Revoked licenses remain owned and would invalidate the whole submission batch.
				licenseResp, err := licenseClient.License(ctx, &licensetypes.QueryLicenseRequest{Id: id})
				if err != nil {
					errs[i] = err
					return
				}
				if licenseResp == nil || licenseResp.License == nil {
					errs[i] = fmt.Errorf("empty license response")
					return
				}
				if licenseResp.License.Status != licensetypes.LICENSE_STATUS_ACTIVE {
					return
				}
				resp, err := queryClient.LicenseDelegation(ctx, &minertypes.QueryLicenseDelegationRequest{LicenseId: id})
				if err == nil && resp == nil {
					err = fmt.Errorf("empty license delegation response")
				}
				errs[i] = err
				eligible[i] = err == nil && !resp.IsDelegated
			}()
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				return nil, fmt.Errorf("failed to query mining eligibility for license %d: %w", candidates[i], err)
			}
		}
		return eligible, nil
	})
	if err != nil {
		return nil, err
	}
	for i, id := range candidates {
		if eligible[i] {
			licenses = append(licenses, id)
		}
	}
	return licenses, nil
}

// GetDelegatedLicenses queries all license IDs delegated to an operator
func (c *ChainClient) GetDelegatedLicenses(ctx context.Context, operatorAddr string) ([]uint64, error) {
	var allLicenses []uint64
	var nextKey []byte

	for {
		resp, err := queryWithEndpointRotation(ctx, c, func() (*minertypes.QueryDelegatedLicensesResponse, error) {
			return c.queryClient.DelegatedLicenses(ctx, &minertypes.QueryDelegatedLicensesRequest{
				Operator: operatorAddr,
				Pagination: &query.PageRequest{
					Key:   nextKey,
					Limit: 1000,
				},
			})
		})
		if err != nil {
			return nil, fmt.Errorf("failed to query delegated licenses: %w", err)
		}

		allLicenses = append(allLicenses, resp.LicenseIds...)

		if resp.Pagination == nil || len(resp.Pagination.NextKey) == 0 {
			break
		}
		nextKey = resp.Pagination.NextKey
	}

	return allLicenses, nil
}

// MonitorEpochs monitors for new epochs and sends them to a channel
func (c *ChainClient) MonitorEpochs(ctx context.Context, epochChan chan<- *minertypes.QueryEpochResponse) error {
	lastEpoch := uint64(0)
	ticker := time.NewTicker(6 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			epoch, err := c.GetCurrentEpoch(ctx)
			if err != nil {
				metricChainReachable.Set(0)
				fmt.Printf("Error querying epoch: %v\n", err)
				continue
			}
			metricChainReachable.Set(1)

			// Epochs never go backwards on-chain, so a lower value means lastEpoch was bogus or the
			// endpoint lags. Reset instead of stalling; processEpoch skips an epoch resent after a lag.
			if epoch.Epoch < lastEpoch {
				fmt.Printf("Epoch went backwards (%d -> %d); resetting epoch tracker\n", lastEpoch, epoch.Epoch)
				lastEpoch = epoch.Epoch
				continue
			}

			if epoch.Epoch > lastEpoch {
				lastEpoch = epoch.Epoch
				select {
				case epochChan <- epoch:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
	}
}
