// Package ginx is the observability middleware chain for Gin services: tracing and HTTP metrics,
// the trace id response header, the correlation id, one log record per request, and panic
// recovery.
//
//	router := gin.New()
//	router.Use(ginx.Middleware(info.Name)...)
//
// By default it uses the OpenTelemetry globals and slog.Default(); the With* options inject them
// instead.
package ginx

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/correlation"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// TraceIDHeader is the response header that names the trace of a request.
const TraceIDHeader = "X-Trace-ID"

// DefaultSkipPaths are the probe paths that are neither traced nor logged.
var DefaultSkipPaths = []string{"/healthz", "/livez", "/readyz", "/metrics"}

// Option changes the chain.
type Option func(*options)

type options struct {
	skipPaths      []string
	panicBody      func(c *gin.Context) any
	logger         *slog.Logger
	tracerProvider trace.TracerProvider
	meterProvider  metric.MeterProvider
	propagator     propagation.TextMapPropagator
}

// WithSkipPaths replaces DefaultSkipPaths.
func WithSkipPaths(paths ...string) Option {
	return func(o *options) { o.skipPaths = paths }
}

// WithPanicResponse sets the JSON body answered after a recovered panic. The default is
// {"error":"internal error"}.
func WithPanicResponse(body func(c *gin.Context) any) Option {
	return func(o *options) { o.panicBody = body }
}

// WithLogger logs to logger instead of slog.Default().
func WithLogger(logger *slog.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// WithTracerProvider creates the server spans with provider instead of the global one.
func WithTracerProvider(provider trace.TracerProvider) Option {
	return func(o *options) { o.tracerProvider = provider }
}

// WithMeterProvider records the HTTP metrics with provider instead of the global one.
func WithMeterProvider(provider metric.MeterProvider) Option {
	return func(o *options) { o.meterProvider = provider }
}

// WithPropagator reads the incoming trace context with propagator instead of the global one.
func WithPropagator(propagator propagation.TextMapPropagator) Option {
	return func(o *options) { o.propagator = propagator }
}

// Middleware returns the chain, in the order to register it: Tracing, TraceID, CorrelationID,
// request logging, Recovery.
//
// Parameters:
//   - service (string): The service name of the server spans.
//   - opts (...Option): Changes to the defaults.
func Middleware(service string, opts ...Option) []gin.HandlerFunc {
	settings := options{
		skipPaths: DefaultSkipPaths,
		panicBody: func(*gin.Context) any { return gin.H{"error": "internal error"} },
	}
	for _, opt := range opts {
		opt(&settings)
	}

	return []gin.HandlerFunc{
		tracing(service, settings),
		TraceID(),
		CorrelationID(),
		requestLogger(settings),
		recovery(settings),
	}
}

// tracing starts a server span per request, named after the route, and records
// http.server.request.duration (the RED metrics). It continues an incoming W3C trace.
func tracing(service string, settings options) gin.HandlerFunc {
	otelOptions := []otelgin.Option{
		otelgin.WithGinFilter(func(c *gin.Context) bool {
			return !slices.Contains(settings.skipPaths, c.Request.URL.Path)
		}),
	}

	if settings.tracerProvider != nil {
		otelOptions = append(otelOptions, otelgin.WithTracerProvider(settings.tracerProvider))
	}

	if settings.meterProvider != nil {
		otelOptions = append(otelOptions, otelgin.WithMeterProvider(settings.meterProvider))
	}

	if settings.propagator != nil {
		otelOptions = append(otelOptions, otelgin.WithPropagators(settings.propagator))
	}

	return otelgin.Middleware(service, otelOptions...)
}

// TraceID answers traced requests with their trace id in X-Trace-ID, so a client reporting a
// problem can name the trace. Register it after the tracing middleware.
func TraceID() gin.HandlerFunc {
	return func(c *gin.Context) {
		if span := trace.SpanContextFromContext(c.Request.Context()); span.HasTraceID() {
			c.Header(TraceIDHeader, span.TraceID().String())
		}

		c.Next()
	}
}

// CorrelationID reuses the X-Correlation-ID of the request, or creates one, stores it in the
// request context for logs and messages, and echoes it in the response.
func CorrelationID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := correlation.Sanitize(c.GetHeader(correlation.Header))

		c.Request = c.Request.WithContext(correlation.With(c.Request.Context(), id))
		c.Header(correlation.Header, id)

		c.Next()
	}
}

// LevelFor is the log level of a request that answered status: error for 5xx, warn for 4xx,
// info otherwise.
func LevelFor(status int) slog.Level {
	switch {
	case status >= http.StatusInternalServerError:
		return slog.LevelError
	case status >= http.StatusBadRequest:
		return slog.LevelWarn
	default:
		return slog.LevelInfo
	}
}

// requestLogger writes one record per request with the Datadog standard HTTP attributes:
// http.method, http.route, http.status_code, http.url_details.path, duration (nanoseconds) and
// network.client.ip.
func requestLogger(settings options) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		path := c.Request.URL.Path

		c.Next()

		if slices.Contains(settings.skipPaths, path) {
			return
		}

		status := c.Writer.Status()

		attrs := []slog.Attr{
			slog.Group("http",
				slog.String("method", c.Request.Method),
				slog.String("route", c.FullPath()),
				slog.Int("status_code", status),
				slog.Group("url_details", slog.String("path", path)),
			),
			slog.Int64("duration", time.Since(start).Nanoseconds()),
			slog.Group("network", slog.Group("client", slog.String("ip", c.ClientIP()))),
		}

		if len(c.Errors) > 0 {
			attrs = append(attrs, slog.Group("error", slog.String("message", c.Errors.String())))
		}

		logger(settings).LogAttrs(c.Request.Context(), LevelFor(status), "HTTP request", attrs...)
	}
}

// recovery recovers a panic, logs it with its stack under error.stack, records it on the span as
// an error, and answers 500. http.ErrAbortHandler is re-panicked, as net/http expects.
func recovery(settings options) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}

			if recovered == http.ErrAbortHandler { //nolint:errorlint // the sentinel is re-panicked unchanged, as net/http expects
				panic(recovered)
			}

			logger(settings).ErrorContext(c.Request.Context(), "Panic recovered",
				slog.Group("error",
					slog.String("message", fmt.Sprint(recovered)),
					slog.String("kind", "panic"),
					slog.String("stack", string(debug.Stack())),
				),
			)

			if span := trace.SpanFromContext(c.Request.Context()); span.IsRecording() {
				span.RecordError(fmt.Errorf("panic: %v", recovered), trace.WithStackTrace(true))
				span.SetStatus(codes.Error, "panic")
			}

			c.AbortWithStatusJSON(http.StatusInternalServerError, settings.panicBody(c))
		}()

		c.Next()
	}
}

func logger(settings options) *slog.Logger {
	if settings.logger != nil {
		return settings.logger
	}

	return slog.Default()
}
