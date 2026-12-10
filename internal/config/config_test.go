package config

import (
	"sync"
	"testing"
)

func TestLoadBatchSize(t *testing.T) {
	t.Setenv(EnvChainGRPCTLS, "")
	for _, tc := range []struct {
		name, value string
		want        int
	}{
		{"default", "", 500},
		{"smaller batches", "20", 20},
		{"chain limit", "500", 500},
		{"oversized", "1000", 500},
		{"zero", "0", 500},
		{"negative", "-1", 500},
		{"invalid", "invalid", 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(EnvBatchSize, tc.value)
			cfg, cfgErr, cfgOnce = nil, nil, sync.Once{}
			t.Cleanup(func() { cfg, cfgErr, cfgOnce = nil, nil, sync.Once{} })
			if err := Load(); err != nil {
				t.Fatal(err)
			}
			if got := Get().BatchSize; got != tc.want {
				t.Fatalf("batch size = %d, want %d", got, tc.want)
			}
		})
	}
}
