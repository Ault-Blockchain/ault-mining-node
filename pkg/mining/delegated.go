package mining

import (
	"context"
	"log"

	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

func (m *MinerManager) startDelegated(ctx context.Context) error {
	type epochSnapshot struct {
		info     *minertypes.QueryEpochResponse
		licenses []uint64
	}
	epochs := make(chan epochSnapshot, 1)
	done := make(chan error, 1)
	go func() {
		done <- m.chainClient.MonitorDelegatedEpochs(ctx, func(info *minertypes.QueryEpochResponse, licenses []uint64) {
			// Keep consuming blocks if VRF work or a submission still occupies the miner.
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
		case epoch := <-epochs:
			if current, err := m.chainClient.GetCurrentEpoch(ctx); err == nil && current.Epoch > epoch.info.Epoch {
				log.Printf("Skipping superseded block event for epoch %d", epoch.info.Epoch)
				continue
			}
			m.licensesMu.Lock()
			m.licenses = epoch.licenses
			if m.stats.StartEpoch == 0 {
				for _, id := range epoch.licenses {
					m.stats.LicenseStats[id] = &LicenseStats{LicenseID: id}
				}
			}
			m.licensesMu.Unlock()
			m.mineEpoch(ctx, epoch.info)
		}
	}
}
