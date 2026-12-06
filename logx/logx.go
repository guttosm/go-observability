// Package logx builds the structured JSON logger every service shares.
//
// Every record carries the unified service tags (service, env, version), and, when logged with a
// context that has a span, the trace and span ids in both the OpenTelemetry form and the form
// Datadog uses to link a log to its trace. More fields can come from the context through
// Enrichers, so an application adds its own identifiers (a saga id, a tenant) without this
// package knowing about them.
package logx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/guttosm/go-observability/servicemeta"
)

// Keys of the standard fields. They follow the Datadog standard attributes, so Datadog parses
// them without a custom pipeline.
const (
	ServiceKey = "service"
	EnvKey     = "env"
	VersionKey = "version"

	TraceIDKey        = "trace_id"
	SpanIDKey         = "span_id"
	DatadogTraceIDKey = "dd.trace_id"
	DatadogSpanIDKey  = "dd.span_id"

	ErrorKey        = "error"
	ErrorMessageKey = "message"
	ErrorKindKey    = "kind"
)

// Enricher adds fields taken from the context to a record.
//
// Implementations must be safe for concurrent use and fast: they run for every record written
// with a context.
type Enricher interface {
	Enrich(ctx context.Context) []slog.Attr
}

// EnricherFunc adapts a function to the Enricher interface.
type EnricherFunc func(ctx context.Context) []slog.Attr

// Enrich calls f.
func (f EnricherFunc) Enrich(ctx context.Context) []slog.Attr { return f(ctx) }

// Option changes how a logger is built.
type Option func(*options)

type options struct {
	level     slog.Leveler
	enrichers []Enricher
	source    bool
}

// WithLevel sets the lowest level written. The default is info.
func WithLevel(level slog.Leveler) Option {
	return func(o *options) { o.level = level }
}

// WithEnrichers adds enrichers after the default trace enricher.
func WithEnrichers(enrichers ...Enricher) Option {
	return func(o *options) { o.enrichers = append(o.enrichers, enrichers...) }
}

// WithSource adds the file and line of the call to each record.
func WithSource() Option {
	return func(o *options) { o.source = true }
}

// ErrInvalidLevel is returned by ParseLevel for a name that is not a level.
var ErrInvalidLevel = errors.New("invalid log level")

// ParseLevel reads a level name, as set in LOG_LEVEL.
//
// Parameters:
//   - name (string): debug, info, warn or error, in any case. Empty means info.
//
// Returns:
//   - slog.Level: The level.
//   - error: ErrInvalidLevel when the name is not a level.
func ParseLevel(name string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}

	return slog.LevelInfo, fmt.Errorf("%w: %q (use debug, info, warn or error)", ErrInvalidLevel, name)
}

// New builds a JSON logger writing to w.
//
// Parameters:
//   - w (io.Writer): Where records go. Services write to stdout, which the Datadog Agent collects.
//   - info (servicemeta.Info): The identity added to every record. Blank env and version are left out.
//   - opts (...Option): WithLevel, WithEnrichers, WithSource.
//
// Returns:
//   - *slog.Logger: The logger.
func New(w io.Writer, info servicemeta.Info, opts ...Option) *slog.Logger {
	settings := options{level: slog.LevelInfo}
	for _, opt := range opts {
		opt(&settings)
	}

	json := slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level:       settings.level,
		AddSource:   settings.source,
		ReplaceAttr: replaceErrors,
	})

	enrichers := append([]Enricher{TraceEnricher()}, settings.enrichers...)

	attrs := []slog.Attr{slog.String(ServiceKey, info.Name)}
	if info.Env != "" {
		attrs = append(attrs, slog.String(EnvKey, info.Env))
	}

	if info.Version != "" {
		attrs = append(attrs, slog.String(VersionKey, info.Version))
	}

	return slog.New(&handler{Handler: json.WithAttrs(attrs), enrichers: enrichers})
}

// Setup builds the logger with New on stdout and installs it as the slog default.
//
// Returns:
//   - *slog.Logger: The installed logger.
func Setup(info servicemeta.Info, opts ...Option) *slog.Logger {
	logger := New(os.Stdout, info, opts...)
	slog.SetDefault(logger)

	return logger
}

// Err returns the attribute of an error, as the Datadog standard attributes name it:
// error.message and error.kind (the Go type of the error).
//
// Use it instead of slog.Any("error", err) so errors are indexed the same way everywhere.
func Err(err error) slog.Attr {
	if err == nil {
		return slog.Attr{}
	}

	return slog.Group(ErrorKey,
		slog.String(ErrorMessageKey, err.Error()),
		slog.String(ErrorKindKey, fmt.Sprintf("%T", err)),
	)
}

// replaceErrors turns a bare error value logged under any key into its message, so a record never
// carries an empty object for an error.
func replaceErrors(_ []string, attr slog.Attr) slog.Attr {
	if err, ok := attr.Value.Any().(error); ok && attr.Value.Kind() == slog.KindAny {
		attr.Value = slog.StringValue(err.Error())
	}

	return attr
}

// handler adds the enrichers' fields to every record.
type handler struct {
	slog.Handler
	enrichers []Enricher
}

// Handle adds the fields of the context, then writes the record.
func (h *handler) Handle(ctx context.Context, record slog.Record) error {
	if ctx != nil {
		for _, enricher := range h.enrichers {
			record.AddAttrs(enricher.Enrich(ctx)...)
		}
	}

	return h.Handler.Handle(ctx, record)
}

// WithAttrs keeps the enrichers on derived loggers.
func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &handler{Handler: h.Handler.WithAttrs(attrs), enrichers: h.enrichers}
}

// WithGroup keeps the enrichers on derived loggers.
func (h *handler) WithGroup(name string) slog.Handler {
	return &handler{Handler: h.Handler.WithGroup(name), enrichers: h.enrichers}
}
