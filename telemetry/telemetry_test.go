package telemetry_test

import (
	"context"
	"testing"

	"github.com/guttosm/go-observability/config"
	"github.com/guttosm/go-observability/telemetry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestNew(t *testing.T) {
	t.Parallel()

	fullService := config.ServiceConfig{Name: "api", Env: "production", Version: "sha-1", CommitSHA: "abc", RepositoryURL: "github.com/o/r"}

	tests := []struct {
		name          string
		service       config.ServiceConfig
		telemetry     config.TelemetryConfig
		withExporter  bool
		wantExporting bool
		wantAttrs     map[string]string
		wantAbsent    []string
	}{
		{
			name: "no export without endpoint", service: fullService,
		},
		{
			name: "no export when disabled, even with an exporter", service: fullService, withExporter: true,
			telemetry: config.TelemetryConfig{TracesEndpoint: "http://agent:4317", Disabled: true},
		},
		{
			name: "resource has unified service tags and git", service: fullService, withExporter: true, wantExporting: true,
			wantAttrs: map[string]string{
				"service.name": "api", "service.version": "sha-1",
				"deployment.environment.name": "production", "deployment.environment": "production",
				"git.commit.sha": "abc", "git.repository_url": "github.com/o/r",
			},
		},
		{
			name: "OTEL_RESOURCE_ATTRIBUTES win", service: fullService, withExporter: true, wantExporting: true,
			telemetry: config.TelemetryConfig{ResourceAttributes: map[string]string{"team": "payments", "service.name": "renamed"}},
			wantAttrs: map[string]string{"team": "payments", "service.name": "renamed"},
		},
		{
			name: "empty service fields are left out", service: config.ServiceConfig{Name: "api"}, withExporter: true, wantExporting: true,
			wantAttrs:  map[string]string{"service.name": "api"},
			wantAbsent: []string{"service.version", "deployment.environment", "git.commit.sha"},
		},
		{
			name: "an endpoint builds the OTLP exporters", service: fullService, wantExporting: true,
			telemetry: config.TelemetryConfig{TracesEndpoint: "http://127.0.0.1:4317", MetricsEndpoint: "http://127.0.0.1:4317"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			exporter := tracetest.NewInMemoryExporter()
			opts := []telemetry.Option{telemetry.WithoutRuntimeMetrics()}

			if tt.withExporter {
				opts = append(opts, telemetry.WithSpanExporter(exporter), telemetry.WithMetricReader(sdkmetric.NewManualReader()))
			}

			cfg := &config.Config{Service: tt.service, Telemetry: tt.telemetry}

			providers, err := telemetry.New(t.Context(), cfg, opts...)
			require.NoError(t, err)

			assert.Equal(t, tt.wantExporting, providers.Exporting)
			assert.NotNil(t, providers.Propagator)

			if !tt.withExporter {
				// Nothing listens on the endpoint: shut down without waiting for an export.
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				_ = providers.Shutdown(ctx)
				return
			}

			t.Cleanup(func() { assert.NoError(t, providers.Shutdown(context.Background())) })

			if !tt.wantExporting {
				return
			}

			_, span := providers.TracerProvider.Tracer("test").Start(t.Context(), "op")
			span.End()

			provider, ok := providers.TracerProvider.(*sdktrace.TracerProvider)
			require.True(t, ok)
			require.NoError(t, provider.ForceFlush(t.Context()))

			spans := exporter.GetSpans()
			require.Len(t, spans, 1)

			got := map[string]string{}
			for _, attr := range spans[0].Resource.Attributes() {
				got[string(attr.Key)] = attr.Value.AsString()
			}

			for key, want := range tt.wantAttrs {
				assert.Equal(t, want, got[key], key)
			}

			for _, key := range tt.wantAbsent {
				assert.NotContains(t, got, key)
			}
		})
	}
}

func TestDeltaTemporality(t *testing.T) {
	t.Parallel()

	tests := []struct {
		kind sdkmetric.InstrumentKind
		want metricdata.Temporality
	}{
		{kind: sdkmetric.InstrumentKindCounter, want: metricdata.DeltaTemporality},
		{kind: sdkmetric.InstrumentKindHistogram, want: metricdata.DeltaTemporality},
		{kind: sdkmetric.InstrumentKindObservableCounter, want: metricdata.DeltaTemporality},
		{kind: sdkmetric.InstrumentKindGauge, want: metricdata.DeltaTemporality},
		{kind: sdkmetric.InstrumentKindUpDownCounter, want: metricdata.CumulativeTemporality},
		{kind: sdkmetric.InstrumentKindObservableUpDownCounter, want: metricdata.CumulativeTemporality},
	}

	for _, tt := range tests {
		t.Run(tt.kind.String(), func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, telemetry.DeltaTemporality(tt.kind))
		})
	}
}
