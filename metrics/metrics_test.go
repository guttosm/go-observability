package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/guttosm/go-observability/metrics"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestDuration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		elapsed   []time.Duration
		attrs     []attribute.KeyValue
		wantCount uint64
		wantMin   float64
	}{
		{name: "one record", elapsed: []time.Duration{30 * time.Millisecond}, wantCount: 1, wantMin: 0.03},
		{name: "several records with attributes", elapsed: []time.Duration{time.Millisecond, 2 * time.Second}, attrs: []attribute.KeyValue{attribute.String("job", "sync")}, wantCount: 2, wantMin: 2.001},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			reader := sdkmetric.NewManualReader()
			meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")

			histogram, err := metrics.Duration(meter, "jobs.duration", "Job duration")
			require.NoError(t, err)

			for _, elapsed := range tt.elapsed {
				metrics.Since(context.Background(), histogram, time.Now().Add(-elapsed), tt.attrs...)
			}

			var data metricdata.ResourceMetrics
			require.NoError(t, reader.Collect(context.Background(), &data))

			got := data.ScopeMetrics[0].Metrics[0]
			assert.Equal(t, "jobs.duration", got.Name)
			assert.Equal(t, "s", got.Unit)

			histogramData, ok := got.Data.(metricdata.Histogram[float64])
			require.True(t, ok)
			require.Len(t, histogramData.DataPoints, 1)

			point := histogramData.DataPoints[0]
			assert.Equal(t, metrics.DurationBuckets, point.Bounds)
			assert.Equal(t, tt.wantCount, point.Count)
			assert.GreaterOrEqual(t, point.Sum, tt.wantMin)
		})
	}
}
