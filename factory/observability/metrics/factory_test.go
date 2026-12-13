// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory_test

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas-core/runtime/appinfo"
	"github.com/altessa-s/go-atlas/factory/observability/metrics"
	"github.com/altessa-s/go-atlas/observability/metrics"
	"github.com/altessa-s/go-atlas/observability/metrics/adapters"
	"github.com/altessa-s/go-atlas/observability/metrics/adapters/memory"

	observabilityconfig "github.com/altessa-s/go-atlas/config/observability"
)

func TestCollectorBuilder_Build_Disabled(t *testing.T) {
	// Nil config
	collector, err := factory.New(nil).Build()
	require.NoError(t, err)
	require.True(t, metrics.IsNoop(collector), "expected Noop collector for nil config")

	// Disabled config
	cfg := &observabilityconfig.Metrics{Enabled: false}
	collector, err = factory.New(cfg).Build()
	require.NoError(t, err)
	require.True(t, metrics.IsNoop(collector), "expected Noop collector for disabled config")
}

func TestCollectorBuilder_Build_Noop(t *testing.T) {
	cfg := &observabilityconfig.Metrics{
		Enabled: true,
		Type:    observabilityconfig.MetricsTypeNoop,
	}

	collector, err := factory.New(cfg).Build()
	require.NoError(t, err)
	// Note: MetricsTypeNoop creates a real collector without adapters, not Noop()
	require.NotNil(t, collector)
}

func TestCollectorBuilder_UsesLoggerForRegistrationErrors(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	c, err := factory.New(&observabilityconfig.Metrics{
		Enabled: true,
		Type:    observabilityconfig.MetricsTypePrometheus,
	}).UseLogger(slog.New(slog.NewTextHandler(&logs, nil))).
		UseAdapter(observabilityconfig.MetricsTypePrometheus, func(*observabilityconfig.MetricsAdapters) (adapters.Adapter, error) {
			return memory.New(), nil
		}).Build()
	require.NoError(t, err)

	opts := metrics.MetricOpts{Name: "conflict"}
	c.Gauge(opts)
	c.Counter(opts)
	require.Contains(t, logs.String(), "reason=descriptor_conflict")
}

func TestCollectorBuilder_ExportsBuildInfo(t *testing.T) {
	version, commit := appinfo.Version, appinfo.Commit
	appinfo.Version, appinfo.Commit = "v1.2.0-beta.3", "0123abc"
	t.Cleanup(func() { appinfo.Version, appinfo.Commit = version, commit })

	adapter := memory.New()
	_, err := factory.New(&observabilityconfig.Metrics{
		Enabled:     true,
		Type:        observabilityconfig.MetricsTypePrometheus,
		ServiceName: "orders",
	}).UseAdapter(observabilityconfig.MetricsTypePrometheus, func(*observabilityconfig.MetricsAdapters) (adapters.Adapter, error) {
		return adapter, nil
	}).Build()
	require.NoError(t, err)

	require.InDelta(t, 1.0, adapter.GaugeValue("orders_build_info", map[string]string{
		"version": "v1.2.0-beta.3",
		"commit":  "0123abc",
	}), 0)
}
