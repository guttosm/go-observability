package otelx_test

import (
	"context"
	"testing"

	"github.com/guttosm/go-observability/otelx"
	"github.com/guttosm/go-observability/servicemeta"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func lookup(env map[string]string) servicemeta.Lookup {
	return func(key string) string { return env[key] }
}

func TestEnabled(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{name: "no endpoint", env: map[string]string{}, want: false},
		{name: "endpoint", env: map[string]string{otelx.EnvEndpoint: "http://agent:4317"}, want: true},
		{name: "traces endpoint", env: map[string]string{otelx.EnvTracesEndpoint: "http://agent:4317"}, want: true},
		{name: "blank endpoint", env: map[string]string{otelx.EnvEndpoint: "  "}, want: false},
		{name: "sdk disabled", env: map[string]string{otelx.EnvEndpoint: "http://agent:4317", otelx.EnvSDKDisabled: "TRUE"}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, otelx.Enabled(lookup(tt.env)))
		})
	}
}

func TestNew(t *testing.T) {
	t.Parallel()

	fullInfo := servicemeta.Info{Name: "api", Env: "production", Version: "sha-1", CommitSHA: "abc", RepositoryURL: "github.com/o/r"}

	tests := []struct {
		name          string
		info          servicemeta.Info
		env           map[string]string
		withExporter  bool
		wantExporting bool
		wantAttrs     map[string]string
		wantAbsent    []string
		wantErr       bool
	}{
		{
			name: "no export without endpoint", info: fullInfo, env: map[string]string{},
		},
		{
			name: "resource has unified service tags and git", info: fullInfo, env: map[string]string{}, withExporter: true, wantExporting: true,
			wantAttrs: map[string]string{
				"service.name": "api", "service.version": "sha-1",
				"deployment.environment.name": "production", "deployment.environment": "production",
				"git.commit.sha": "abc", "git.repository_url": "github.com/o/r",
			},
		},
		{
			name: "OTEL variables win", info: fullInfo, withExporter: true, wantExporting: true,
			env:       map[string]string{otelx.EnvResourceAttributes: "team=payments, region=us%20east", otelx.EnvServiceName: "renamed"},
			wantAttrs: map[string]string{"team": "payments", "region": "us east", "service.name": "renamed"},
		},
		{
			name: "blank info fields are left out", info: servicemeta.Info{Name: "api"}, env: map[string]string{}, withExporter: true, wantExporting: true,
			wantAttrs:  map[string]string{"service.name": "api"},
			wantAbsent: []string{"service.version", "deployment.environment", "git.commit.sha"},
		},
		{
			name: "malformed resource attributes", info: fullInfo, withExporter: true,
			env: map[string]string{otelx.EnvResourceAttributes: "novalue"}, wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			exporter := tracetest.NewInMemoryExporter()
			opts := []otelx.Option{otelx.WithLookup(lookup(tt.env)), otelx.WithoutRuntimeMetrics()}

			if tt.withExporter {
				opts = append(opts, otelx.WithSpanExporter(exporter), otelx.WithMetricReader(sdkmetric.NewManualReader()))
			}

			telemetry, err := otelx.New(context.Background(), tt.info, opts...)
			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, telemetry.Shutdown(context.Background())) })

			assert.Equal(t, tt.wantExporting, telemetry.Exporting)
			assert.NotNil(t, telemetry.Propagator)

			if !tt.wantExporting {
				return
			}

			_, span := telemetry.TracerProvider.Tracer("test").Start(context.Background(), "op")
			span.End()

			provider, ok := telemetry.TracerProvider.(*sdktrace.TracerProvider)
			require.True(t, ok)
			require.NoError(t, provider.ForceFlush(context.Background()))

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

			assert.Equal(t, tt.want, otelx.DeltaTemporality(tt.kind))
		})
	}
}
