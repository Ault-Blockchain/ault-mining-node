package mining

import (
	"context"
	"sync/atomic"
	"time"

	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

const maxSelfMiningBlockLag = 30 * time.Second

func (m *MinerManager) startSelfMining(ctx context.Context) error {
	epochs := make(chan *minertypes.QueryEpochResponse, 1)
	done := make(chan error, 1)
	go func() {
		done <- m.chainClient.MonitorSelfMiningEpochs(ctx, func(info *minertypes.QueryEpochResponse, height int64, blockTime time.Time, licenses []uint64) {
			m.licensesMu.Lock()
			gainedLicenses := len(m.indexedLicenses) == 0 && len(licenses) > 0
			notify := info != nil && (m.indexedHeight == 0 || m.indexedEpoch != info.Epoch || gainedLicenses)
			m.indexedHeight = height
			m.indexedBlockTime = blockTime
			m.indexedLicenses = licenses
			if info != nil {
				m.indexedEpoch = info.Epoch
			}
			m.licensesMu.Unlock()

			if notify {
				select {
				case <-epochs:
				default:
				}
				epochs <- info
			}
		})
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-done:
			return err
		case info := <-epochs:
			if info.Epoch == atomic.LoadUint64(&m.stats.LastProcessedEpoch) {
				continue
			}
			licenses, ready := m.waitForIndexedLicenses(ctx, info.Epoch)
			if !ready {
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
			m.mineEpoch(ctx, info)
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
		height := m.indexedHeight
		blockTime := m.indexedBlockTime
		licenses := m.indexedLicenses
		m.licensesMu.RUnlock()
		if indexedEpoch > epoch {
			return nil, false
		}
		if err == nil && !tipTime.IsZero() && height > 0 && !blockTime.IsZero() && indexedEpoch == epoch && tipTime.Sub(blockTime) <= maxSelfMiningBlockLag {
			return licenses, ctx.Err() == nil
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return nil, false
}
