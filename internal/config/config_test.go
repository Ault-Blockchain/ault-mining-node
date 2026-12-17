package config

import (
	"sync"
	"testing"
	"time"
)

func TestLoadBatchSize(t *testing.T) {
	t.Setenv(EnvChainGRPCTLS, "")
	t.Setenv(EnvChainQueryTimeout, "")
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

func TestLoadChainQueryTimeout(t *testing.T) {
	t.Setenv(EnvChainGRPCTLS, "")
	for _, tc := range []struct {
		name, value string
		want        time.Duration
	}{
		{"default", "", 30 * time.Second},
		{"override", "75s", 75 * time.Second},
		{"missing unit", "30", 0},
		{"zero", "0s", 0},
		{"negative", "-1s", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(EnvChainQueryTimeout, tc.value)
			cfg, cfgErr, cfgOnce = nil, nil, sync.Once{}
			t.Cleanup(func() { cfg, cfgErr, cfgOnce = nil, nil, sync.Once{} })
			err := Load()
			if tc.want == 0 {
				if err == nil {
					t.Fatalf("Load accepted CHAIN_QUERY_TIMEOUT=%q", tc.value)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := Get().QueryTimeout; got != tc.want {
				t.Fatalf("query timeout = %s, want %s", got, tc.want)
			}
		})
	}
}
