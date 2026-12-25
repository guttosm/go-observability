package middleware

import (
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// DefaultSkipPaths are the probe paths that are neither traced nor logged.
var DefaultSkipPaths = []string{"/healthz", "/livez", "/readyz", "/metrics"}

// Option changes a middleware.
type Option func(*options)

type options struct {
	skipPaths      []string
	panicBody      func(c *gin.Context) any
	tracerProvider trace.TracerProvider
	meterProvider  metric.MeterProvider
	propagator     propagation.TextMapPropagator
	shape          bool
	shapeLimits    RequestShapeLimits
	sanitizePath   func(c *gin.Context, path string) string
}

// newOptions applies opts to the defaults.
func newOptions(opts []Option) options {
	o := options{
		skipPaths: DefaultSkipPaths,
		panicBody: func(*gin.Context) any { return gin.H{"error": "internal error"} },
	}
	for _, opt := range opts {
		opt(&o)
	}

	return o
}

// WithSkipPaths replaces DefaultSkipPaths: requests to these paths are neither traced nor logged.
func WithSkipPaths(paths ...string) Option {
	return func(o *options) { o.skipPaths = paths }
}

// WithPanicResponse sets the JSON body answered after a recovered panic. The default is
// {"error":"internal error"}.
func WithPanicResponse(body func(c *gin.Context) any) Option {
	return func(o *options) { o.panicBody = body }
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

// WithRequestShape makes RequestLogger describe what each request carried, by name only: the
// media type and the size of the body, the names of its top-level fields, the names of the query
// parameters, and the size of the response. No value of the body or of the query is read into
// the log. It is off by default; the caps are the Default* constants, see
// WithRequestShapeLimits to change them.
func WithRequestShape() Option {
	return func(o *options) { o.shape = true }
}

// WithRequestShapeLimits is WithRequestShape with other caps. A field of limits that is zero or
// negative keeps its default.
func WithRequestShapeLimits(limits RequestShapeLimits) Option {
	return func(o *options) {
		o.shape = true
		o.shapeLimits = limits
	}
}

// WithPathSanitizer makes RequestLogger write http.url_details.path as the result of fn instead
// of the path the client sent. Use it in a service whose paths hold personal data: an
// identifier typed into a URL is logged with every request, and a URL that matches no route
// (a 404) has no http.route to read instead. MaskDigits is a ready-made fn.
//
// Parameters:
//   - fn: called once per logged request, after the handlers, with the context of the request
//     and its path (decoded, without the query). It may read c.FullPath() and the parameters of
//     the route to decide. It runs on every request: keep it cheap. A nil fn keeps the path
//     as it was sent.
//
// It changes the request line only. The server span of Tracing still carries the path as it
// was sent, in url.path, and the query in url.query: mask those where the spans are processed
// (a collector or an agent rule). WithSkipPaths compares the path as it was sent.
func WithPathSanitizer(fn func(c *gin.Context, path string) string) Option {
	return func(o *options) { o.sanitizePath = fn }
}
