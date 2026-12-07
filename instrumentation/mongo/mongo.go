// Package mongo traces the commands of the official MongoDB v2 driver as client spans.
//
//	options.Client().ApplyURI(uri).SetMonitor(mongo.Monitor())
//
// It is a small command monitor of its own: the OpenTelemetry contrib instrumentation for the v2
// driver has no tagged release, and a library must not pin an untagged commit.
package mongo

import (
	"context"
	"sync"

	"go.mongodb.org/mongo-driver/v2/event"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
)

// InstrumentationName is the scope of the spans.
const InstrumentationName = "github.com/guttosm/go-observability/instrumentation/mongo"

// Option changes the monitor.
type Option func(*monitor)

// WithTracerProvider creates the spans with provider instead of the global one.
func WithTracerProvider(provider trace.TracerProvider) Option {
	return func(m *monitor) { m.provider = provider }
}

// Monitor returns a command monitor that starts a span "mongodb <command>" for every command run
// inside a trace. Command bodies are not recorded, so no document value is reported.
func Monitor(opts ...Option) *event.CommandMonitor {
	m := &monitor{}
	for _, opt := range opts {
		opt(m)
	}

	return &event.CommandMonitor{Started: m.started, Succeeded: m.succeeded, Failed: m.failed}
}

type monitor struct {
	provider trace.TracerProvider
	spans    sync.Map // request id (int64) -> trace.Span
}

func (m *monitor) tracer() trace.Tracer {
	if m.provider != nil {
		return m.provider.Tracer(InstrumentationName)
	}

	return otel.Tracer(InstrumentationName)
}

func (m *monitor) started(ctx context.Context, e *event.CommandStartedEvent) {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return
	}

	attrs := []attribute.KeyValue{
		semconv.DBSystemNameMongoDB,
		attribute.String("db.system", "mongodb"),
		semconv.DBNamespace(e.DatabaseName),
		semconv.DBOperationName(e.CommandName),
	}

	if collection, ok := e.Command.Lookup(e.CommandName).StringValueOK(); ok {
		attrs = append(attrs, semconv.DBCollectionName(collection))
	}

	_, span := m.tracer().Start(ctx, "mongodb "+e.CommandName,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...),
	)

	m.spans.Store(e.RequestID, span)
}

func (m *monitor) succeeded(_ context.Context, e *event.CommandSucceededEvent) {
	if span, ok := m.end(e.RequestID); ok {
		span.End()
	}
}

func (m *monitor) failed(_ context.Context, e *event.CommandFailedEvent) {
	if span, ok := m.end(e.RequestID); ok {
		span.RecordError(e.Failure)
		span.SetStatus(codes.Error, "command failed")
		span.End()
	}
}

func (m *monitor) end(requestID int64) (trace.Span, bool) {
	value, ok := m.spans.LoadAndDelete(requestID)
	if !ok {
		return nil, false
	}

	span, ok := value.(trace.Span)

	return span, ok
}
