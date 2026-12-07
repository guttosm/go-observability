// Package propagation moves the trace context and the correlation id in and out of message
// headers, so a flow keeps one trace across HTTP, Kafka and any other transport.
//
// The package functions use the global propagator telemetry.Setup installs. A Propagator built with
// New uses the one it is given, for code that injects its dependencies.
package propagation

import (
	"context"

	"github.com/guttosm/go-observability/correlation"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// Propagator injects and extracts the trace context and the correlation id.
type Propagator struct {
	text propagation.TextMapPropagator
}

// New returns a Propagator using text. Nil means the global propagator at each call.
func New(text propagation.TextMapPropagator) Propagator {
	return Propagator{text: text}
}

func (p Propagator) propagator() propagation.TextMapPropagator {
	if p.text != nil {
		return p.text
	}

	return otel.GetTextMapPropagator()
}

// Inject writes the trace context and correlation id of ctx into a carrier.
//
// Behavior:
//   - Writes the W3C traceparent, tracestate and baggage.
//   - Writes correlation_id unless the carrier already has one: the producer's id wins.
func (p Propagator) Inject(ctx context.Context, carrier propagation.TextMapCarrier) {
	p.propagator().Inject(ctx, carrier)

	if carrier.Get(correlation.MessageHeader) != "" {
		return
	}

	if id := correlation.ID(ctx); id != "" {
		carrier.Set(correlation.MessageHeader, id)
	}
}

// Extract reads the trace context and correlation id of a carrier into ctx.
func (p Propagator) Extract(ctx context.Context, carrier propagation.TextMapCarrier) context.Context {
	ctx = p.propagator().Extract(ctx, carrier)

	if id := carrier.Get(correlation.MessageHeader); id != "" {
		ctx = correlation.With(ctx, id)
	}

	return ctx
}

// InjectMap is Inject for headers kept in a map. headers must not be nil.
func (p Propagator) InjectMap(ctx context.Context, headers map[string]string) {
	p.Inject(ctx, propagation.MapCarrier(headers))
}

// ExtractMap is Extract for headers kept in a map. nil is allowed.
func (p Propagator) ExtractMap(ctx context.Context, headers map[string]string) context.Context {
	if len(headers) == 0 {
		return ctx
	}

	return p.Extract(ctx, propagation.MapCarrier(headers))
}

// Inject is Propagator.Inject with the global propagator.
func Inject(ctx context.Context, carrier propagation.TextMapCarrier) {
	Propagator{}.Inject(ctx, carrier)
}

// Extract is Propagator.Extract with the global propagator.
func Extract(ctx context.Context, carrier propagation.TextMapCarrier) context.Context {
	return Propagator{}.Extract(ctx, carrier)
}

// InjectMap is Propagator.InjectMap with the global propagator.
func InjectMap(ctx context.Context, headers map[string]string) {
	Propagator{}.InjectMap(ctx, headers)
}

// ExtractMap is Propagator.ExtractMap with the global propagator.
func ExtractMap(ctx context.Context, headers map[string]string) context.Context {
	return Propagator{}.ExtractMap(ctx, headers)
}
