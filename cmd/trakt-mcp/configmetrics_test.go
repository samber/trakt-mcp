package main

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/samber/trakt-mcp/internal/obs"
)

func TestConfigSettings(t *testing.T) {
	t.Parallel()

	cfg := serveConfig(t, "--rate-limit-reads=11", "--rate-limit-writes=12", "--rate-limit-global=13", "--enable-dcr=false")

	reg := prometheus.NewRegistry()
	obs.RegisterConfig(reg, configSettings(cfg))

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}

	got := map[string]float64{}

	for _, f := range families {
		got[strings.TrimPrefix(f.GetName(), "trakt_mcp_config_")] = f.GetMetric()[0].GetGauge().GetValue()
	}

	want := map[string]float64{
		"rate_limit_reads_per_minute":  11,
		"rate_limit_writes_per_minute": 12,
		"rate_limit_global_per_minute": 13,
		"dcr_enabled":                  0,
	}

	if len(got) != len(want) {
		t.Fatalf("settings = %v, want %v", got, want)
	}

	for name, v := range want {
		if got[name] != v {
			t.Errorf("config_%s = %v, want %v", name, got[name], v)
		}
	}
}
