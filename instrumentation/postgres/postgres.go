// Package postgres reports the SQL statements of a pgx connection or pool as client spans.
//
//	config.ConnConfig.Tracer = postgres.New("ledger")
package postgres

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
)

// InstrumentationName is the scope of the spans.
const InstrumentationName = "github.com/guttosm/go-observability/instrumentation/postgres"

type spanKey struct{}

// Tracer is a pgx.QueryTracer.
//
// Only statements that run inside a trace get a span: background loops that poll the database
// every few hundred milliseconds would otherwise send a one-span trace each time. Pass
// WithRootSpans to trace them too.
type Tracer struct {
	database  string
	provider  trace.TracerProvider
	rootSpans bool
}

var _ pgx.QueryTracer = (*Tracer)(nil)

// Option changes a Tracer.
type Option func(*Tracer)

// WithTracerProvider sends spans to provider instead of the global one.
func WithTracerProvider(provider trace.TracerProvider) Option {
	return func(t *Tracer) { t.provider = provider }
}

// WithRootSpans traces statements that run outside any trace.
func WithRootSpans() Option {
	return func(t *Tracer) { t.rootSpans = true }
}

// New returns a tracer for the statements run against database.
func New(database string, opts ...Option) *Tracer {
	tracer := &Tracer{database: database}
	for _, opt := range opts {
		opt(tracer)
	}

	return tracer
}

// TraceQueryStart starts a span named "postgresql <OPERATION>". Only the statement text is
// recorded: arguments are bound apart, so no row value is reported.
func (t *Tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !t.rootSpans && !trace.SpanContextFromContext(ctx).IsValid() {
		return ctx
	}

	operation := Operation(data.SQL)

	ctx, span := t.tracer().Start(ctx, "postgresql "+operation,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemNamePostgreSQL,
			attribute.String("db.system", "postgresql"),
			semconv.DBNamespace(t.database),
			semconv.DBOperationName(operation),
			semconv.DBQueryText(strings.TrimSpace(data.SQL)),
		),
	)

	return context.WithValue(ctx, spanKey{}, span)
}

// TraceQueryEnd ends the span. pgx.ErrNoRows is an answer, not a failure.
func (t *Tracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	span, ok := ctx.Value(spanKey{}).(trace.Span)
	if !ok {
		return
	}

	if data.Err != nil && !errors.Is(data.Err, pgx.ErrNoRows) {
		span.RecordError(data.Err)
		span.SetStatus(codes.Error, "statement failed")
	}

	span.End()
}

func (t *Tracer) tracer() trace.Tracer {
	if t.provider != nil {
		return t.provider.Tracer(InstrumentationName)
	}

	return otel.Tracer(InstrumentationName)
}

// Operation returns the first keyword of a statement in upper case, skipping comment lines, or
// QUERY when there is none.
func Operation(sql string) string {
	for line := range strings.Lines(sql) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "--") {
			continue
		}

		return strings.ToUpper(strings.Fields(line)[0])
	}

	return "QUERY"
}
