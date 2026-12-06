// Package metricx holds the conventions for application metrics, on top of the OpenTelemetry
// metric API.
//
// Conventions:
//   - Names are lowercase, dot-separated, namespaced by domain: payments.transfer.completed.
//   - Units follow UCUM: "s" for durations, "By" for bytes, "{transfer}" for counts of things.
//   - Durations are histograms in seconds with DurationBuckets, so p50/p95/p99 work in Datadog.
//   - Attributes are low-cardinality: never ids, emails or free text.
package metricx

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// DurationBuckets are the histogram boundaries, in seconds, for request and job durations:
// from 5 ms to 60 s.
var DurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}

// Meter returns the meter of an instrumentation scope, usually the import path of the package
// that records the metrics. It uses the provider otelx.Setup installed, so it is a no-op when
// nothing is exported.
func Meter(scope string) metric.Meter {
	return otel.Meter(scope)
}

// Duration creates a histogram for durations in seconds with DurationBuckets.
//
// Parameters:
//   - meter (metric.Meter): The meter of the package.
//   - name (string): The metric name, such as payments.transfer.duration.
//   - description (string): What is measured.
//
// Returns:
//   - metric.Float64Histogram: The histogram.
//   - error: When the instrument cannot be created.
func Duration(meter metric.Meter, name, description string) (metric.Float64Histogram, error) {
	return meter.Float64Histogram(name,
		metric.WithUnit("s"),
		metric.WithDescription(description),
		metric.WithExplicitBucketBoundaries(DurationBuckets...),
	)
}

// Since records the time elapsed since start on a duration histogram.
func Since(ctx context.Context, histogram metric.Float64Histogram, start time.Time, attrs ...attribute.KeyValue) {
	histogram.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attrs...))
}
