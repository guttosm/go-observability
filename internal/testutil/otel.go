package testutil

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// OTel is a tracer provider recording into memory and the W3C propagator.
type OTel struct {
	Recorder   *tracetest.SpanRecorder
	Provider   *sdktrace.TracerProvider
	Propagator propagation.TextMapPropagator
}

// NewOTel returns a OTel shut down when the test ends.
func NewOTel(t *testing.T) OTel {
	t.Helper()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))

	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })

	return OTel{
		Recorder:   recorder,
		Provider:   provider,
		Propagator: propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}),
	}
}
