package logging

import (
	"context"
	"encoding/binary"
	"log/slog"
	"strconv"

	"go.opentelemetry.io/otel/trace"
)

// TraceEnricher adds the ids of the span in the context: trace_id and span_id in hex, as
// OpenTelemetry writes them, and dd.trace_id and dd.span_id, the lower 64 bits in decimal, which
// is how Datadog links a log to an OpenTelemetry trace.
//
// It is always installed by New.
func TraceEnricher() Enricher {
	return EnricherFunc(func(ctx context.Context) []slog.Attr {
		span := trace.SpanContextFromContext(ctx)
		if !span.HasTraceID() {
			return nil
		}

		traceID, spanID := span.TraceID(), span.SpanID()

		return []slog.Attr{
			slog.String(TraceIDKey, traceID.String()),
			slog.String(SpanIDKey, spanID.String()),
			slog.String(DatadogTraceIDKey, strconv.FormatUint(binary.BigEndian.Uint64(traceID[8:]), 10)),
			slog.String(DatadogSpanIDKey, strconv.FormatUint(binary.BigEndian.Uint64(spanID[:]), 10)),
		}
	})
}

// ContextValue returns an enricher that adds key with the string a context getter returns, when
// it is not empty. It is the usual way to log an identifier the application keeps in the context:
//
//	logging.ContextValue("saga_id", saga.IDFromContext)
func ContextValue(key string, get func(context.Context) string) Enricher {
	return EnricherFunc(func(ctx context.Context) []slog.Attr {
		if value := get(ctx); value != "" {
			return []slog.Attr{slog.String(key, value)}
		}

		return nil
	})
}
