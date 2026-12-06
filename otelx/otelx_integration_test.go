//go:build integration

package otelx_test

import (
	"context"
	"io"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/guttosm/go-observability/otelx"
	"github.com/guttosm/go-observability/servicemeta"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

// collectorConfig receives OTLP over gRPC and prints everything, so the test reads what arrived.
const collectorConfig = `receivers:
  otlp:
    protocols:
      grpc:
        endpoint: 0.0.0.0:4317
exporters:
  debug:
    verbosity: detailed
service:
  pipelines:
    traces: {receivers: [otlp], exporters: [debug]}
    metrics: {receivers: [otlp], exporters: [debug]}
`

var (
	collector testcontainers.Container
	endpoint  string
)

func TestMain(m *testing.M) {
	ctx := context.Background()

	var err error

	collector, err = testcontainers.Run(ctx, "otel/opentelemetry-collector-contrib:0.140.0",
		testcontainers.WithExposedPorts("4317/tcp"),
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader: strings.NewReader(collectorConfig), ContainerFilePath: "/etc/otelcol-contrib/config.yaml", FileMode: 0o644,
		}),
		testcontainers.WithWaitStrategy(wait.ForLog("Everything is ready")),
	)
	if err != nil {
		log.Fatalf("start the collector: %v", err)
	}

	if endpoint, err = collector.PortEndpoint(ctx, "4317/tcp", ""); err != nil {
		log.Fatalf("collector endpoint: %v", err)
	}

	code := m.Run()

	_ = collector.Terminate(ctx)

	os.Exit(code)
}

func collectorLogs(t *testing.T) string {
	t.Helper()

	reader, err := collector.Logs(context.Background())
	require.NoError(t, err)

	defer func() { _ = reader.Close() }()

	data, err := io.ReadAll(reader)
	require.NoError(t, err)

	return string(data)
}

func TestExportOverOTLP(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		info   servicemeta.Info
		signal func(t *testing.T, telemetry *otelx.Telemetry, marker string)
	}{
		{
			name: "span with unified service tags",
			info: servicemeta.Info{Name: "it-traces", Env: "integration", Version: "sha-it1"},
			signal: func(t *testing.T, telemetry *otelx.Telemetry, marker string) {
				t.Helper()
				_, span := telemetry.TracerProvider.Tracer("it").Start(context.Background(), marker)
				span.End()
			},
		},
		{
			name: "delta counter",
			info: servicemeta.Info{Name: "it-metrics", Env: "integration", Version: "sha-it2"},
			signal: func(t *testing.T, telemetry *otelx.Telemetry, marker string) {
				t.Helper()
				counter, err := telemetry.MeterProvider.Meter("it").Int64Counter(marker, metric.WithUnit("{event}"))
				require.NoError(t, err)
				counter.Add(context.Background(), 3)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()

			spans, err := otlptracegrpc.New(ctx, otlptracegrpc.WithEndpoint(endpoint), otlptracegrpc.WithInsecure())
			require.NoError(t, err)

			metrics, err := otlpmetricgrpc.New(ctx, otlpmetricgrpc.WithEndpoint(endpoint), otlpmetricgrpc.WithInsecure(),
				otlpmetricgrpc.WithTemporalitySelector(otelx.DeltaTemporality))
			require.NoError(t, err)

			telemetry, err := otelx.New(ctx, tt.info,
				otelx.WithLookup(func(string) string { return "" }),
				otelx.WithoutRuntimeMetrics(),
				otelx.WithSpanExporter(spans),
				otelx.WithMetricReader(sdkmetric.NewPeriodicReader(metrics)),
			)
			require.NoError(t, err)

			marker := "it." + strings.ReplaceAll(tt.info.Name, "-", ".")
			tt.signal(t, telemetry, marker)

			require.NoError(t, telemetry.Shutdown(ctx), "flush to the collector")

			assert.Eventually(t, func() bool {
				logs := collectorLogs(t)
				return strings.Contains(logs, marker) &&
					strings.Contains(logs, "service.name: Str("+tt.info.Name+")") &&
					strings.Contains(logs, "deployment.environment.name: Str(integration)") &&
					strings.Contains(logs, "service.version: Str("+tt.info.Version+")")
			}, 20*time.Second, 250*time.Millisecond)
		})
	}
}
