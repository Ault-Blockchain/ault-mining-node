package mining

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	stdlog "log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ProtonMail/go-ecvrf/ecvrf"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zeebo/blake3"

	"golang.org/x/crypto/sha3"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"

	"cosmossdk.io/log"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/Ault-Blockchain/ault-miner-node/internal/config"
	"github.com/Ault-Blockchain/ault/v2/x/miner/keeper"
	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

func TestMain(m *testing.M) {
	// Set up environment for tests
	os.Setenv("CHAIN_ID", "ault_904-1")
	os.Unsetenv(config.EnvBatchSize)
	config.Load()
	os.Exit(m.Run())
}

type fakeChainClient struct {
	currentEpoch      *minertypes.QueryEpochResponse
	currentErr        error
	getCurrentEpoch   func(context.Context) (*minertypes.QueryEpochResponse, error)
	delegatedLicenses []uint64
	delegatedErr      error
	ownedLicenses     []uint64
	submissions       [][]minertypes.WorkSubmission
	mu                sync.Mutex
	miningLicenses    func(context.Context, bool) ([]uint64, error)
	miningEpochs      func(context.Context, bool, func(*minertypes.QueryEpochResponse, time.Time, []uint64)) error
	latestBlockTime   func(context.Context) (time.Time, error)
	miningAgent       bool
	submitErr         error
}

func (f *fakeChainClient) UsesMiningAgent() bool {
	return f.miningAgent
}

func (f *fakeChainClient) GetOwnerAddress() (sdk.AccAddress, error) {
	return sdk.AccAddress([]byte("owner_addr____________")), nil
}

func (f *fakeChainClient) GetOwnerKeyInfo(ctx context.Context, owner string) (*minertypes.QueryOwnerKeyResponse, error) {
	return nil, nil
}

func (f *fakeChainClient) GetLicenseMinerInfo(ctx context.Context, licenseID uint64) (*minertypes.QueryLicenseMinerInfoResponse, error) {
	return nil, nil
}

func (f *fakeChainClient) GetMiningLicenses(ctx context.Context, _ string, selfMining bool) ([]uint64, error) {
	if f.miningLicenses != nil {
		return f.miningLicenses(ctx, selfMining)
	}
	if selfMining {
		return f.ownedLicenses, nil
	}
	if f.delegatedErr != nil {
		return nil, f.delegatedErr
	}
	if f.delegatedLicenses != nil {
		return f.delegatedLicenses, nil
	}
	return []uint64{1}, nil
}

func (f *fakeChainClient) MonitorMiningEpochs(ctx context.Context, selfMining bool, publish func(*minertypes.QueryEpochResponse, time.Time, []uint64)) error {
	return f.miningEpochs(ctx, selfMining, publish)
}

func (f *fakeChainClient) LatestBlockTime(ctx context.Context) (time.Time, error) {
	return f.latestBlockTime(ctx)
}

func (f *fakeChainClient) GetParams(ctx context.Context) (*minertypes.Params, error) {
	return nil, nil
}

func (f *fakeChainClient) BatchSubmitWork(ctx context.Context, workResults []minertypes.WorkSubmission) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	copied := append([]minertypes.WorkSubmission(nil), workResults...)
	f.submissions = append(f.submissions, copied)
	if f.submitErr != nil {
		return "", f.submitErr
	}
	return "txhash", nil
}

func (f *fakeChainClient) GetCurrentEpoch(ctx context.Context) (*minertypes.QueryEpochResponse, error) {
	if f.getCurrentEpoch != nil {
		return f.getCurrentEpoch(ctx)
	}
	if f.currentErr != nil {
		return nil, f.currentErr
	}
	return f.currentEpoch, nil
}

func (f *fakeChainClient) SetOwnerVRFKey(ctx context.Context, vrfPubkey []byte, nonce uint64, autoPoP bool) error {
	return nil
}

func (f *fakeChainClient) GetChainID() string {
	return "ault_904-1"
}

func (f *fakeChainClient) Close() {}

func TestStreamingMinerUsesEventLicenseSnapshots(t *testing.T) {
	for _, tc := range []struct {
		name         string
		startsBehind bool
		catchesUp    bool
		skipsAhead   bool
	}{
		{name: "gRPC at event epoch"},
		{name: "gRPC catches up after event", startsBehind: true, catchesUp: true},
		{name: "gRPC skips past event", startsBehind: true, skipsAhead: true},
		{name: "gRPC stays behind", startsBehind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				priv, err := ecvrf.GenerateKey(bytes.NewReader(make([]byte, 32)))
				require.NoError(t, err)
				t.Setenv(config.EnvVRFKey, hex.EncodeToString(priv.Bytes()))
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				var publish func(*minertypes.QueryEpochResponse, time.Time, []uint64)
				var lookups uint64
				var grpcEpoch atomic.Pointer[minertypes.QueryEpochResponse]
				chainClient := &fakeChainClient{
					getCurrentEpoch: func(context.Context) (*minertypes.QueryEpochResponse, error) {
						return grpcEpoch.Load(), nil
					},
					miningLicenses: func(context.Context, bool) ([]uint64, error) {
						atomic.AddUint64(&lookups, 1)
						return nil, errors.New("unexpected mining license lookup")
					},
					miningEpochs: func(ctx context.Context, selfMining bool, update func(*minertypes.QueryEpochResponse, time.Time, []uint64)) error {
						if selfMining {
							return errors.New("expected delegated mining")
						}
						publish = update
						<-ctx.Done()
						return ctx.Err()
					},
				}
				manager, err := NewStreamingMinerManager(chainClient, false)
				require.NoError(t, err)
				done := make(chan error, 1)
				go func() { done <- manager.Start(ctx) }()
				synctest.Wait()
				require.NotNil(t, publish)

				for i, id := range []uint64{7, 8} {
					epoch := &minertypes.QueryEpochResponse{
						Epoch: uint64(100 + i), Seed: make([]byte, 32), Threshold: bytes.Repeat([]byte{0xff}, 32),
					}
					if tc.startsBehind {
						previous := *epoch
						previous.Epoch--
						grpcEpoch.Store(&previous)
					} else {
						grpcEpoch.Store(epoch)
					}
					submissionsBefore := len(chainClient.submissions)
					publish(epoch, time.Time{}, []uint64{id})
					synctest.Wait()
					if tc.startsBehind {
						require.Len(t, chainClient.submissions, submissionsBefore)
						switch {
						case tc.catchesUp:
							grpcEpoch.Store(epoch)
						case tc.skipsAhead:
							next := *epoch
							next.Epoch++
							grpcEpoch.Store(&next)
						}
						time.Sleep(15 * time.Second)
						synctest.Wait()
					}
					if tc.startsBehind && !tc.catchesUp {
						require.Len(t, chainClient.submissions, submissionsBefore)
						require.Equal(t, []uint64{id}, manager.GetLicenses())
						continue
					}
					require.Len(t, chainClient.submissions, submissionsBefore+1)
					require.Equal(t, id, chainClient.submissions[submissionsBefore][0].LicenseId)
				}
				require.Zero(t, atomic.LoadUint64(&lookups))
				cancel()
				require.ErrorIs(t, <-done, context.Canceled)
			})
		})
	}
}

func TestNewMinerManagerMiningLicenses(t *testing.T) {
	priv, err := ecvrf.GenerateKey(rand.Reader)
	require.NoError(t, err)
	t.Setenv(config.EnvVRFKey, hex.EncodeToString(priv.Bytes()))
	for _, tc := range []struct {
		name             string
		selfMining       bool
		owned, delegated []uint64
		initial          []uint64
		want             []uint64
		queryErr         error
		wantErr          string
	}{
		{name: "delegated", delegated: []uint64{2}, want: []uint64{2}},
		{name: "self mining excludes delegated", selfMining: true, owned: []uint64{1}, delegated: []uint64{2}, want: []uint64{1}},
		{name: "operator mining excludes owned", owned: []uint64{1}, delegated: []uint64{2}, want: []uint64{2}},
		{name: "owned only", selfMining: true, owned: []uint64{1}, delegated: []uint64{}, want: []uint64{1}},
		{name: "awaiting ownership", selfMining: true},
		{name: "awaiting delegation", delegated: []uint64{}},
		{name: "reuses startup licenses", initial: []uint64{3}, queryErr: errors.New("unexpected second lookup"), want: []uint64{3}},
		{name: "query failure", queryErr: errors.New("rpc unavailable"), wantErr: "rpc unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeChainClient{ownedLicenses: tc.owned, delegatedLicenses: tc.delegated, delegatedErr: tc.queryErr}
			manager, err := NewMinerManager(f, tc.selfMining, tc.initial...)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.want, manager.GetLicenses())
			assert.Len(t, manager.stats.LicenseStats, len(tc.want))
		})
	}
}

func TestBuildOwnerPoP(t *testing.T) {
	owner := sdk.AccAddress([]byte("test_owner__________"))
	vrfPubkey := make([]byte, 32)
	nonce := uint64(42)

	// Fill with test data
	for i := range vrfPubkey {
		vrfPubkey[i] = byte(i)
	}

	chainID := uint64(262144) // test chain ID
	registrationEpoch := uint64(0)
	popMsg := BuildOwnerPoP(chainID, owner.Bytes(), vrfPubkey, registrationEpoch, nonce)

	// Verify the message structure
	assert.NotNil(t, popMsg)
	assert.Len(t, popMsg, 32) // Keccak256 output

	// Build expected message with V2 format
	var expected []byte
	expected = append(expected, []byte("AULT/OWNER-VRF/V1")...)

	chainIDBytes := make([]byte, 8)
	binary.BigEndian.PutUint64(chainIDBytes, chainID)
	expected = append(expected, chainIDBytes...)

	expected = append(expected, owner.Bytes()...)
	expected = append(expected, vrfPubkey...)

	registrationBytes := make([]byte, 8)
	binary.BigEndian.PutUint64(registrationBytes, registrationEpoch)
	expected = append(expected, registrationBytes...)

	nonceBytes := make([]byte, 8)
	binary.BigEndian.PutUint64(nonceBytes, nonce)
	expected = append(expected, nonceBytes...)

	// Hash and compare
	hash := sha3.NewLegacyKeccak256()
	hash.Write(expected)
	expectedHash := hash.Sum(nil)

	assert.Equal(t, expectedHash, popMsg)
}

func TestProcessEpochJumpsToCurrentEpoch(t *testing.T) {
	priv, err := ecvrf.GenerateKey(rand.Reader)
	require.NoError(t, err)
	pub, err := priv.Public()
	require.NoError(t, err)

	currentSeed := make([]byte, 32)
	currentSeed[0] = 0x78
	threshold := make([]byte, 32)
	for i := range threshold {
		threshold[i] = 0xff
	}

	chainClient := &fakeChainClient{
		currentEpoch: &minertypes.QueryEpochResponse{
			Epoch:     120,
			Seed:      currentSeed,
			Threshold: threshold,
		},
	}
	manager := &MinerManager{
		ownerAddr:   sdk.AccAddress([]byte("owner_addr____________")),
		vrfPrivKey:  priv.Bytes(),
		vrfPubKey:   pub.Bytes(),
		licenses:    []uint64{1},
		chainClient: chainClient,
		stats: &MiningStats{
			LicenseStats: map[uint64]*LicenseStats{
				1: {LicenseID: 1},
			},
		},
	}

	staleSeed := make([]byte, 32)
	staleSeed[0] = 0x64
	manager.processEpoch(context.Background(), &minertypes.QueryEpochResponse{
		Epoch:     100,
		Seed:      staleSeed,
		Threshold: threshold,
	})

	require.Len(t, chainClient.submissions, 1)
	require.Len(t, chainClient.submissions[0], 1)
	assert.Equal(t, uint64(120), chainClient.submissions[0][0].Epoch)
	assert.Equal(t, uint64(120), manager.stats.StartEpoch)
	assert.Equal(t, uint64(120), atomic.LoadUint64(&manager.stats.LastProcessedEpoch))

	// A resent epoch, directly or via the jump, must not be processed again.
	for _, epoch := range []uint64{120, 100} {
		manager.processEpoch(context.Background(), &minertypes.QueryEpochResponse{
			Epoch:     epoch,
			Seed:      staleSeed,
			Threshold: threshold,
		})
	}
	assert.Len(t, chainClient.submissions, 1)
}

func TestMineEpochWarnsWhileOperatorKeySigns(t *testing.T) {
	for _, tc := range []struct {
		name        string
		miningAgent bool
		wantWarning bool
	}{
		{name: "operator key", wantWarning: true},
		{name: "mining agent", miningAgent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			prev := stdlog.Writer()
			stdlog.SetOutput(&logs)
			t.Cleanup(func() { stdlog.SetOutput(prev) })

			manager := &MinerManager{
				chainClient: &fakeChainClient{miningAgent: tc.miningAgent},
				stats:       &MiningStats{LicenseStats: map[uint64]*LicenseStats{}},
			}
			// Warn on every epoch, not only at startup.
			for epoch := uint64(1); epoch <= 2; epoch++ {
				manager.mineEpoch(context.Background(), &minertypes.QueryEpochResponse{Epoch: epoch, Seed: make([]byte, 32)})
			}
			want := 0
			if tc.wantWarning {
				want = 2
			}
			assert.Equal(t, want, strings.Count(logs.String(), config.EnvOperatorAddress))
		})
	}
}

func TestSubmitBatchWorkClassifiesAgentFailures(t *testing.T) {
	for _, tc := range []struct {
		err  string
		want string
	}{
		{err: "agent tx rejected code=3: agent not found", want: "agent_not_authorized"},
		{err: "agent tx rejected code=9: AGENT_TYPE_UNSPECIFIED cannot sign msg type *types.MsgBatchSubmitWork: message type not allowed for agent tx", want: "agent_not_authorized"},
		{err: "agent tx rejected code=42: block time: 2026-01-01 00:01:00 +0000 UTC, timeout timestamp: 2026-01-01 00:00:00 +0000 UTC: tx timeout", want: "agent_tx_timeout"},
		{err: "agent tx rejected code=10: unordered tx ttl exceeds 5m0s: agent transaction is invalid", want: "agent_tx_timeout"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			manager := &MinerManager{
				chainClient: &fakeChainClient{submitErr: errors.New(tc.err)},
				stats:       &MiningStats{LicenseStats: map[uint64]*LicenseStats{}},
			}
			before := submitFailures(t, tc.want)
			manager.submitBatchWork(context.Background(), []minertypes.WorkSubmission{{LicenseId: 1, Epoch: 1}})
			assert.Equal(t, before+1, submitFailures(t, tc.want))
		})
	}
}

// submitFailures reads miner_submit_failures_total for reason.
func submitFailures(t *testing.T, reason string) float64 {
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != "miner_submit_failures_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "reason" && label.GetValue() == reason {
					return metric.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

func TestProcessEpochSplitsBatchesAtChainLimit(t *testing.T) {
	priv, err := ecvrf.GenerateKey(bytes.NewReader(make([]byte, 32)))
	require.NoError(t, err)
	threshold := make([]byte, 32)
	for i := range threshold {
		threshold[i] = 0xff
	}
	chainClient := &fakeChainClient{
		currentEpoch:      &minertypes.QueryEpochResponse{Epoch: 100, Seed: make([]byte, 32), Threshold: threshold},
		delegatedLicenses: make([]uint64, 501),
	}
	for i := range chainClient.delegatedLicenses {
		chainClient.delegatedLicenses[i] = uint64(i + 1)
	}
	manager := &MinerManager{
		ownerAddr:   sdk.AccAddress([]byte("owner_addr____________")),
		vrfPrivKey:  priv.Bytes(),
		licenses:    chainClient.delegatedLicenses,
		chainClient: chainClient,
		stats:       &MiningStats{LicenseStats: make(map[uint64]*LicenseStats)},
	}
	manager.processEpoch(context.Background(), chainClient.currentEpoch)

	require.Len(t, chainClient.submissions, 2)
	assert.Len(t, chainClient.submissions[0], 500)
	assert.Len(t, chainClient.submissions[1], 1)
	seen := make(map[uint64]bool)
	for _, batch := range chainClient.submissions {
		for _, submission := range batch {
			require.False(t, seen[submission.LicenseId], "duplicate license %d", submission.LicenseId)
			seen[submission.LicenseId] = true
		}
	}
	assert.Len(t, seen, 501)
}

func TestSelfMiningSubmitsOnlyWithCaughtUpLicenseState(t *testing.T) {
	for _, tc := range []struct {
		name string
		lag  time.Duration
		want []uint64
	}{
		{name: "skip stale snapshot before mining", lag: 31 * time.Second, want: []uint64{7, 8}},
		{name: "check for a new tip before submission", want: []uint64{7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				priv, err := ecvrf.GenerateKey(bytes.NewReader(make([]byte, 32)))
				require.NoError(t, err)
				t.Setenv(config.EnvVRFKey, hex.EncodeToString(priv.Bytes()))
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				epoch := &minertypes.QueryEpochResponse{
					Epoch: 100, Seed: make([]byte, 32), Threshold: bytes.Repeat([]byte{0xff}, 32),
				}
				blockTime := time.Now()
				var publish func(*minertypes.QueryEpochResponse, time.Time, []uint64)
				var tipChecks int
				chainClient := &fakeChainClient{
					currentEpoch: epoch,
					miningEpochs: func(ctx context.Context, selfMining bool, update func(*minertypes.QueryEpochResponse, time.Time, []uint64)) error {
						if !selfMining {
							return errors.New("expected self-mining")
						}
						publish = update
						<-ctx.Done()
						return ctx.Err()
					},
					latestBlockTime: func(context.Context) (time.Time, error) {
						tipChecks++
						if tipChecks == 1 {
							return blockTime.Add(tc.lag), nil
						}
						return blockTime.Add(31 * time.Second), nil
					},
				}
				manager, err := NewStreamingMinerManager(chainClient, true)
				require.NoError(t, err)
				done := make(chan error, 1)
				go func() { done <- manager.Start(ctx) }()
				synctest.Wait()

				require.NotNil(t, publish)
				publish(epoch, blockTime, []uint64{7, 9})
				synctest.Wait()
				require.Empty(t, chainClient.submissions, "the license index is 31 seconds behind")
				publish(epoch, blockTime.Add(time.Second), []uint64{7, 8})
				time.Sleep(time.Second)
				synctest.Wait()

				require.Len(t, chainClient.submissions, 1)
				var ids []uint64
				for _, work := range chainClient.submissions[0] {
					ids = append(ids, work.LicenseId)
				}
				require.ElementsMatch(t, tc.want, ids)
				cancel()
				require.ErrorIs(t, <-done, context.Canceled)
			})
		})
	}
}

func TestProcessEpochFallsBackToRequestedEpochWhenCurrentEpochQueryFails(t *testing.T) {
	priv, err := ecvrf.GenerateKey(rand.Reader)
	require.NoError(t, err)
	pub, err := priv.Public()
	require.NoError(t, err)

	seed := make([]byte, 32)
	seed[0] = 0x64
	threshold := make([]byte, 32)
	for i := range threshold {
		threshold[i] = 0xff
	}

	chainClient := &fakeChainClient{
		currentErr: errors.New("rpc unavailable"),
	}
	manager := &MinerManager{
		ownerAddr:   sdk.AccAddress([]byte("owner_addr____________")),
		vrfPrivKey:  priv.Bytes(),
		vrfPubKey:   pub.Bytes(),
		licenses:    []uint64{1},
		chainClient: chainClient,
		stats: &MiningStats{
			LicenseStats: map[uint64]*LicenseStats{
				1: {LicenseID: 1},
			},
		},
	}

	manager.processEpoch(context.Background(), &minertypes.QueryEpochResponse{
		Epoch:     100,
		Seed:      seed,
		Threshold: threshold,
	})

	require.Len(t, chainClient.submissions, 1)
	require.Len(t, chainClient.submissions[0], 1)
	assert.Equal(t, uint64(100), chainClient.submissions[0][0].Epoch)
	assert.Equal(t, uint64(100), manager.stats.StartEpoch)
	assert.Equal(t, uint64(100), atomic.LoadUint64(&manager.stats.LastProcessedEpoch))
}

func TestBuildVRFMessage(t *testing.T) {
	seed := make([]byte, 32)
	licenseID := uint64(123)
	owner := sdk.AccAddress([]byte("test_owner__________"))

	// Fill seed with test data
	for i := range seed {
		seed[i] = byte(i * 3)
	}

	// Chain ID is set in TestMain via config.Load()
	msg := BuildVRFMessage(seed, licenseID, owner)

	// Verify output
	assert.NotNil(t, msg)
	assert.Len(t, msg, 32) // Keccak256 output
}

func TestClientBindingMatchesKeeper(t *testing.T) {
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(i)
	}
	licenseID := uint64(7)
	owner := sdk.AccAddress([]byte("owner_addr____________"))

	// Chain ID is set in TestMain via config.Load()

	// Client-computed message
	clientMsg := BuildVRFMessage(seed, licenseID, owner)

	// Keeper-computed message (needs a context with ChainID)
	ctx := sdk.NewContext(nil, tmproto.Header{ChainID: "ault_904-1"}, false, log.NewNopLogger())
	keeperMsg := keeper.BuildVRFMessage(ctx, seed, licenseID, owner)

	assert.Equal(t, keeperMsg, clientMsg)
}

func TestGenerateVRFProof(t *testing.T) {
	// Generate test ECVRF key
	priv, err := ecvrf.GenerateKey(rand.Reader)
	require.NoError(t, err)

	// Generate proof
	message := make([]byte, 32)
	rand.Read(message)

	y, proof, err := GenerateVRFProof(priv.Bytes(), message)
	require.NoError(t, err)

	// Verify outputs
	assert.Len(t, y, 32)
	assert.Len(t, proof, 80) // ECVRF proof size

	// Verify deterministic
	y2, proof2, err := GenerateVRFProof(priv.Bytes(), message)
	require.NoError(t, err)
	assert.Equal(t, y, y2)
	assert.Equal(t, proof, proof2)
}

func TestIsBelowThreshold(t *testing.T) {
	tests := []struct {
		name      string
		y         []byte
		threshold []byte
		expected  bool
	}{
		{
			name:      "y below threshold",
			y:         []byte{0x00, 0x01},
			threshold: []byte{0x00, 0x02},
			expected:  true,
		},
		{
			name:      "y equal to threshold",
			y:         []byte{0x00, 0x02},
			threshold: []byte{0x00, 0x02},
			expected:  false,
		},
		{
			name:      "y above threshold",
			y:         []byte{0x00, 0x03},
			threshold: []byte{0x00, 0x02},
			expected:  false,
		},
		{
			name:      "longer values",
			y:         make([]byte, 32),
			threshold: []byte{0xFF, 0xFF, 0xFF, 0xFF},
			expected:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsBelowThreshold(tt.y, tt.threshold)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestSolvePoW(t *testing.T) {
	seed := make([]byte, 32)
	licenseID := uint64(1)
	y := make([]byte, 32)

	// Test with low difficulty
	kFixed := uint32(8) // 8 leading zero bits (1 byte)

	nonce, err := SolvePoW(seed, licenseID, y, kFixed)
	require.NoError(t, err)
	assert.Len(t, nonce, 8)

	// Verify the solution
	licenseBytes := make([]byte, 8)
	binary.BigEndian.PutUint64(licenseBytes, licenseID)
	msg := append(seed, licenseBytes...)
	msg = append(msg, y...)
	msg = append(msg, nonce...)

	hash := blake3.Sum256(msg)
	assert.True(t, hasLeadingZeros(hash[:], int(kFixed)))
}

func TestHasLeadingZeros(t *testing.T) {
	tests := []struct {
		name     string
		hash     []byte
		k        int
		expected bool
	}{
		{
			name:     "8 leading zeros (1 byte)",
			hash:     []byte{0x00, 0xFF, 0xFF},
			k:        8,
			expected: true,
		},
		{
			name:     "16 leading zeros (2 bytes)",
			hash:     []byte{0x00, 0x00, 0xFF},
			k:        16,
			expected: true,
		},
		{
			name:     "4 leading zeros",
			hash:     []byte{0x0F, 0xFF},
			k:        4,
			expected: true,
		},
		{
			name:     "not enough zeros",
			hash:     []byte{0x01, 0x00},
			k:        8,
			expected: false,
		},
		{
			name:     "12 leading zeros (1.5 bytes)",
			hash:     []byte{0x00, 0x0F, 0xFF},
			k:        12,
			expected: true,
		},
		{
			name:     "12 leading zeros fail",
			hash:     []byte{0x00, 0x1F, 0xFF},
			k:        12,
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := hasLeadingZeros(tt.hash, tt.k)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func BenchmarkVRFProof(b *testing.B) {
	priv, _ := ecvrf.GenerateKey(rand.Reader)
	message := make([]byte, 32)
	rand.Read(message)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		GenerateVRFProof(priv.Bytes(), message)
	}
}

func BenchmarkPoW(b *testing.B) {
	seed := make([]byte, 32)
	licenseID := uint64(1)
	y := make([]byte, 32)
	kFixed := uint32(16) // 16 leading zeros

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		SolvePoW(seed, licenseID, y, kFixed)
	}
}
