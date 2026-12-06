// Package testotel builds OpenTelemetry providers private to one test, so tests never touch the
// globals and can run in parallel.
package testotel

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// Kit is a tracer provider recording into memory and the W3C propagator.
type Kit struct {
	Recorder   *tracetest.SpanRecorder
	Provider   *sdktrace.TracerProvider
	Propagator propagation.TextMapPropagator
}

// New returns a Kit shut down when the test ends.
func New(t *testing.T) Kit {
	t.Helper()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))

	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })

	return Kit{
		Recorder:   recorder,
		Provider:   provider,
		Propagator: propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}),
	}
}
