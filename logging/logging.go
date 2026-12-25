// Package logging builds the structured JSON logger every service shares.
//
// Every record carries the unified service tags (service, env, version), and, when logged with a
// context that has a span, the trace and span ids in both the OpenTelemetry form and the form
// Datadog uses to link a log to its trace. More fields can come from the context through
// Enrichers, so an application adds its own identifiers (a saga id, a tenant) without this
// package knowing about them.
//
// Decision and DependencyFailure write the two lines that explain a request line: what the
// service decided (evt.name, evt.outcome, evt.reason) and which dependency failed
// (dependency.name, dependency.operation, error.kind).
//
// A redaction guard is on by default: the value of an attribute whose key names a secret or
// personal data (password, token, email, cpf, ...) is written as "[REDACTED]". See WithRedaction
// for the rule. It catches a mistake; it does not make it safe to log such values.
package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/guttosm/go-observability/config"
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
	enrichers   []Enricher
	source      bool
	redact      bool
	extraDenied []string
	allowedKeys []string
}

// WithEnrichers adds enrichers after the default trace enricher.
func WithEnrichers(enrichers ...Enricher) Option {
	return func(o *options) { o.enrichers = append(o.enrichers, enrichers...) }
}

// WithSource adds the file and line of the call to each record.
func WithSource() Option {
	return func(o *options) { o.source = true }
}

// WithRedaction keeps the redaction guard on, which is the default, and adds extraDenied to the
// deny words: password, passwd, secret, token, authorization, cookie, api_key, apikey, cpf,
// email, ssn and card_number.
//
// The guard masks the value of an attribute with RedactedValue when its key is denied, at any
// depth: in a group, in the attributes of a derived logger (With), in what a slog.LogValuer
// returns, and for everything under a WithGroup with a denied name. A key is compared in lower
// case and split into words on "_", "." and "-":
//   - it is denied when a deny word is the whole key or one of its words: "refresh_token",
//     "user.email" and "client_secret" are masked;
//   - unless its last word is hmac, id, type, count, bytes, ttl, expires or length, which
//     describe a secret without holding it: "email_hmac", "token_type" and "token_id" pass.
//
// It is a guard against a mistake, not a reason to log secrets: it sees keys, not what a value
// holds. A secret in a message, under another key, or inside a value logged with slog.Any is
// not masked.
func WithRedaction(extraDenied ...string) Option {
	return func(o *options) {
		o.redact = true
		o.extraDenied = append(o.extraDenied, extraDenied...)
	}
}

// WithoutRedaction turns the redaction guard off.
func WithoutRedaction() Option {
	return func(o *options) { o.redact = false }
}

// WithAllowedKeys exempts keys from the redaction guard: an attribute whose key is one of them,
// whatever its case, is never masked. It is for a key that holds a deny word without holding a
// secret, such as "email_template".
func WithAllowedKeys(keys ...string) Option {
	return func(o *options) { o.allowedKeys = append(o.allowedKeys, keys...) }
}

// New builds a JSON logger writing to w.
//
// Parameters:
//   - w: where records go. Services write to stdout, which the Datadog Agent collects.
//   - cfg: the loaded configuration: cfg.Service is added to every record (an empty env or
//     version is left out) and cfg.Log.Level is the lowest level written.
//   - opts: WithEnrichers, WithSource, WithRedaction, WithoutRedaction, WithAllowedKeys.
//
// Returns:
//   - *slog.Logger: the logger.
//
// Behavior:
//   - The redaction guard is on unless WithoutRedaction is given: see WithRedaction.
func New(w io.Writer, cfg *config.Config, opts ...Option) *slog.Logger {
	settings := options{redact: true}
	for _, opt := range opts {
		opt(&settings)
	}

	info := cfg.Service

	var json slog.Handler = slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level:       cfg.Log.Level,
		AddSource:   settings.source,
		ReplaceAttr: replaceErrors,
	})

	// The guard is the last handler before the output, so it also sees what the enrichers add.
	if settings.redact {
		json = &redactingHandler{next: json, rules: newRedaction(settings.extraDenied, settings.allowedKeys)}
	}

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
// Parameters:
//   - cfg: the loaded configuration, as for New.
//   - opts: as for New.
//
// Returns:
//   - *slog.Logger: the installed logger.
func Setup(cfg *config.Config, opts ...Option) *slog.Logger {
	logger := New(os.Stdout, cfg, opts...)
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
	// The kind is checked first: Value.Any boxes a string or a number, an allocation for every
	// attribute of every record.
	if attr.Value.Kind() != slog.KindAny {
		return attr
	}

	if err, ok := attr.Value.Any().(error); ok {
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
