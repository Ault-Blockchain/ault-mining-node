package client

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// metricChainReachable reports whether the block subscription is receiving
// committed blocks. The ault-exporter uses it for the AultMinerChainUnreachable alert.
var metricChainReachable = promauto.NewGauge(prometheus.GaugeOpts{
	Name: "miner_chain_reachable",
	Help: "1 after receiving a committed block, 0 when the block subscription is interrupted.",
})
