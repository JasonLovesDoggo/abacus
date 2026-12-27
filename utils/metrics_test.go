package utils

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// The drops were counted in one variable and exported from another, so
// /metrics always said 0.
func TestSSEDropsAreExported(t *testing.T) {
	registry := prometheus.NewRegistry()
	registerSSEDrops(registry)

	exported := func() map[string]float64 {
		families, err := registry.Gather()
		require.NoError(t, err)

		values := map[string]float64{}
		for _, family := range families {
			values[family.GetName()] = family.GetMetric()[0].GetCounter().GetValue()
		}

		return values
	}

	before := exported()
	SSEClientDrops.Add(2)
	SSEMessageDrops.Add(3)

	after := exported()
	require.EqualValues(t, 2, after["abacus_sse_client_drops_total"]-before["abacus_sse_client_drops_total"])
	require.EqualValues(t, 3, after["abacus_sse_message_drops_total"]-before["abacus_sse_message_drops_total"])
}
