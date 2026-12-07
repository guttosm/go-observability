// Package kafka carries the trace context through franz-go records and traces producing and
// consuming them.
//
//	tracer := kafka.New()                       // globals, or inject with options
//	ctx, span := tracer.StartProduce(ctx, record) // before client.Produce; end it in the callback
//	ctx, span := tracer.StartConsume(ctx, record) // for each fetched record
package kafka

import (
	"context"
	"slices"
	"strconv"

	"github.com/guttosm/go-observability/propagation"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelpropagation "go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
)

// InstrumentationName is the scope of the spans.
const InstrumentationName = "github.com/guttosm/go-observability/instrumentation/kafka"

// Carrier adapts the headers of a record to the OpenTelemetry TextMapCarrier.
type Carrier struct {
	Record *kgo.Record
}

var _ otelpropagation.TextMapCarrier = Carrier{}

// Get returns the value of the last header named key.
func (c Carrier) Get(key string) string {
	for _, header := range slices.Backward(c.Record.Headers) {
		if header.Key == key {
			return string(header.Value)
		}
	}

	return ""
}

// Set replaces the header named key, or adds it.
func (c Carrier) Set(key, value string) {
	for i := range c.Record.Headers {
		if c.Record.Headers[i].Key == key {
			c.Record.Headers[i].Value = []byte(value)
			return
		}
	}

	c.Record.Headers = append(c.Record.Headers, kgo.RecordHeader{Key: key, Value: []byte(value)})
}

// Keys returns the header names.
func (c Carrier) Keys() []string {
	keys := make([]string, 0, len(c.Record.Headers))
	for _, header := range c.Record.Headers {
		keys = append(keys, header.Key)
	}

	return keys
}

// Tracer traces records.
type Tracer struct {
	provider   trace.TracerProvider
	propagator propagation.Propagator
}

// Option changes a Tracer.
type Option func(*Tracer)

// WithTracerProvider creates the spans with provider instead of the global one.
func WithTracerProvider(provider trace.TracerProvider) Option {
	return func(t *Tracer) { t.provider = provider }
}

// WithPropagator writes and reads the trace context with propagator instead of the global one.
func WithPropagator(propagator otelpropagation.TextMapPropagator) Option {
	return func(t *Tracer) { t.propagator = propagation.New(propagator) }
}

// New returns a Tracer.
func New(opts ...Option) *Tracer {
	tracer := &Tracer{}
	for _, opt := range opts {
		opt(tracer)
	}

	return tracer
}

// StartProduce starts a producer span "publish <topic>" and writes its context and the
// correlation id into the record headers. End the span when the produce callback runs.
func (t *Tracer) StartProduce(ctx context.Context, record *kgo.Record) (context.Context, trace.Span) {
	ctx, span := t.tracer().Start(ctx, "publish "+record.Topic,
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(attributes(record)...),
	)

	t.propagator.Inject(ctx, Carrier{Record: record})

	return ctx, span
}

// StartConsume continues the trace of a record with a consumer span "process <topic>". The
// returned context also carries the correlation id of the record.
func (t *Tracer) StartConsume(ctx context.Context, record *kgo.Record) (context.Context, trace.Span) {
	ctx = t.propagator.Extract(ctx, Carrier{Record: record})

	return t.tracer().Start(ctx, "process "+record.Topic,
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(append(attributes(record),
			semconv.MessagingKafkaOffset(int(record.Offset)),
			semconv.MessagingDestinationPartitionID(strconv.Itoa(int(record.Partition))),
		)...),
	)
}

func (t *Tracer) tracer() trace.Tracer {
	if t.provider != nil {
		return t.provider.Tracer(InstrumentationName)
	}

	return otel.Tracer(InstrumentationName)
}

func attributes(record *kgo.Record) []attribute.KeyValue {
	return []attribute.KeyValue{
		semconv.MessagingSystemKafka,
		semconv.MessagingDestinationName(record.Topic),
	}
}
