//go:build integration

package telemetry_test

import (
	"context"
	"io"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/guttosm/go-observability/config"
	"github.com/guttosm/go-observability/telemetry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.opentelemetry.io/otel/metric"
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

// TestExportOverOTLP exports to a real collector through the endpoints of the configuration, as
// a service in Kubernetes exports to the Datadog Agent of its node.
func TestExportOverOTLP(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		service config.ServiceConfig
		signal  func(t *testing.T, providers *telemetry.Telemetry, marker string)
	}{
		{
			name:    "span with unified service tags",
			service: config.ServiceConfig{Name: "it-traces", Env: "integration", Version: "sha-it1"},
			signal: func(t *testing.T, providers *telemetry.Telemetry, marker string) {
				t.Helper()
				_, span := providers.TracerProvider.Tracer("it").Start(t.Context(), marker)
				span.End()
			},
		},
		{
			name:    "delta counter",
			service: config.ServiceConfig{Name: "it-metrics", Env: "integration", Version: "sha-it2"},
			signal: func(t *testing.T, providers *telemetry.Telemetry, marker string) {
				t.Helper()
				counter, err := providers.MeterProvider.Meter("it").Int64Counter(marker, metric.WithUnit("{event}"))
				require.NoError(t, err)
				counter.Add(t.Context(), 3)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()

			cfg := &config.Config{
				Service:   tt.service,
				Telemetry: config.TelemetryConfig{TracesEndpoint: "http://" + endpoint, MetricsEndpoint: "http://" + endpoint},
			}

			providers, err := telemetry.New(ctx, cfg, telemetry.WithoutRuntimeMetrics())
			require.NoError(t, err)
			require.True(t, providers.Exporting)

			marker := "it." + strings.ReplaceAll(tt.service.Name, "-", ".")
			tt.signal(t, providers, marker)

			require.NoError(t, providers.Shutdown(ctx), "flush to the collector")

			assert.Eventually(t, func() bool {
				logs := collectorLogs(t)
				return strings.Contains(logs, marker) &&
					strings.Contains(logs, "service.name: Str("+tt.service.Name+")") &&
					strings.Contains(logs, "deployment.environment.name: Str(integration)") &&
					strings.Contains(logs, "service.version: Str("+tt.service.Version+")")
			}, 20*time.Second, 250*time.Millisecond)
		})
	}
}
