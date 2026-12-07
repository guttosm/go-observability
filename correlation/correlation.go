// Package correlation carries the correlation id of a flow: the id of the request that started
// it, kept through every log record, outgoing call and message the flow produces.
//
// Unlike a trace id, a correlation id may come from the client and survives across systems that
// do not propagate traces.
package correlation

import (
	"context"

	"github.com/google/uuid"
	"github.com/guttosm/go-observability/logging"
)

// Names of the id where it travels.
const (
	// Header is the HTTP header.
	Header = "X-Correlation-ID"
	// MessageHeader is the message (Kafka, queue) header.
	MessageHeader = "correlation_id"
	// LogKey is the log field.
	LogKey = "correlation_id"
	// MaxLength is the longest id accepted from a caller; longer ones are replaced.
	MaxLength = 128
)

type contextKey struct{}

// With returns a context that carries id.
func With(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, contextKey{}, id)
}

// ID returns the correlation id of the context, or an empty string.
func ID(ctx context.Context) string {
	id, _ := ctx.Value(contextKey{}).(string)
	return id
}

// Sanitize returns id when it is usable and a new random id otherwise.
func Sanitize(id string) string {
	if id == "" || len(id) > MaxLength {
		return uuid.NewString()
	}

	return id
}

// Enricher adds correlation_id to the log records of a context that has one.
func Enricher() logging.Enricher {
	return logging.ContextValue(LogKey, ID)
}
