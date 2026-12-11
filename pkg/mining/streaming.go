package mining

import (
	"context"
	"log"
	"sync/atomic"
	"time"

	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

const maxSelfMiningBlockLag = 30 * time.Second

func (m *MinerManager) startStreaming(ctx context.Context) error {
	type epochSnapshot struct {
		info     *minertypes.QueryEpochResponse
		licenses []uint64
	}
	epochs := make(chan epochSnapshot, 1)
	done := make(chan error, 1)
	go func() {
		done <- m.chainClient.MonitorMiningEpochs(ctx, m.selfMining, func(info *minertypes.QueryEpochResponse, blockTime time.Time, licenses []uint64) {
			if m.selfMining {
				m.licensesMu.Lock()
				gainedLicenses := len(m.indexedLicenses) == 0 && len(licenses) > 0
				notify := info != nil && (m.indexedBlockTime.IsZero() || m.indexedEpoch != info.Epoch || gainedLicenses)
				m.indexedBlockTime = blockTime
				m.indexedLicenses = licenses
				if info != nil {
					m.indexedEpoch = info.Epoch
				}
				m.licensesMu.Unlock()
				if !notify {
					return
				}
			}

			// Keep indexing blocks while the miner works on the current epoch.
			select {
			case <-epochs:
			default:
			}
			epochs <- epochSnapshot{info, licenses}
		})
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-done:
			return err
		case snapshot := <-epochs:
			licenses := snapshot.licenses
			if m.selfMining {
				if snapshot.info.Epoch == atomic.LoadUint64(&m.stats.LastProcessedEpoch) {
					continue
				}
				var ready bool
				licenses, ready = m.waitForIndexedLicenses(ctx, snapshot.info.Epoch)
				if !ready {
					continue
				}
			} else if current, err := m.chainClient.GetCurrentEpoch(ctx); err == nil && current.Epoch > snapshot.info.Epoch {
				log.Printf("Skipping superseded block event for epoch %d", snapshot.info.Epoch)
				continue
			}
			m.licensesMu.Lock()
			m.licenses = licenses
			if m.stats.StartEpoch == 0 {
				for _, id := range licenses {
					m.stats.LicenseStats[id] = &LicenseStats{LicenseID: id}
				}
			}
			m.licensesMu.Unlock()
			m.mineEpoch(ctx, snapshot.info)
		}
	}
}

func (m *MinerManager) waitForIndexedLicenses(ctx context.Context, epoch uint64) ([]uint64, bool) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for ctx.Err() == nil {
		tipTime, err := m.chainClient.LatestBlockTime(ctx)
		m.licensesMu.RLock()
		indexedEpoch := m.indexedEpoch
		blockTime := m.indexedBlockTime
		licenses := m.indexedLicenses
		m.licensesMu.RUnlock()
		if indexedEpoch > epoch {
			return nil, false
		}
		if err == nil && !tipTime.IsZero() && !blockTime.IsZero() && indexedEpoch == epoch && tipTime.Sub(blockTime) <= maxSelfMiningBlockLag {
			return licenses, ctx.Err() == nil
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return nil, false
}
