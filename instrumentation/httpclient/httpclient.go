// Package httpclient builds HTTP clients whose outgoing calls are traced, measured and carry the
// trace context and correlation id, so the callee continues the same trace.
package httpclient

import (
	"net/http"
	"time"

	"github.com/guttosm/go-observability/correlation"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// DefaultTimeout bounds a whole call when no timeout is given.
const DefaultTimeout = 10 * time.Second

// Option changes the client.
type Option func(*options)

type options struct {
	timeout time.Duration
	base    http.RoundTripper
	otel    []otelhttp.Option
}

// WithTimeout bounds a whole call. Zero or less means DefaultTimeout.
func WithTimeout(timeout time.Duration) Option {
	return func(o *options) { o.timeout = timeout }
}

// WithBase sends the requests through base instead of http.DefaultTransport.
func WithBase(base http.RoundTripper) Option {
	return func(o *options) { o.base = base }
}

// WithTracerProvider creates the client spans with provider instead of the global one.
func WithTracerProvider(provider trace.TracerProvider) Option {
	return func(o *options) { o.otel = append(o.otel, otelhttp.WithTracerProvider(provider)) }
}

// WithMeterProvider records the client metrics with provider instead of the global one.
func WithMeterProvider(provider metric.MeterProvider) Option {
	return func(o *options) { o.otel = append(o.otel, otelhttp.WithMeterProvider(provider)) }
}

// WithPropagator writes the trace context with propagator instead of the global one.
func WithPropagator(propagator propagation.TextMapPropagator) Option {
	return func(o *options) { o.otel = append(o.otel, otelhttp.WithPropagators(propagator)) }
}

// New returns a client with an instrumented transport.
func New(opts ...Option) *http.Client {
	settings := apply(opts)

	return &http.Client{Timeout: settings.timeout, Transport: transport(settings)}
}

// Transport returns the instrumented transport alone: every request gets a client span,
// http.client.request.duration, the W3C traceparent and X-Correlation-ID.
func Transport(opts ...Option) http.RoundTripper {
	return transport(apply(opts))
}

func apply(opts []Option) options {
	settings := options{base: http.DefaultTransport}
	for _, opt := range opts {
		opt(&settings)
	}

	if settings.timeout <= 0 {
		settings.timeout = DefaultTimeout
	}

	return settings
}

func transport(settings options) http.RoundTripper {
	return otelhttp.NewTransport(correlationTransport{base: settings.base}, settings.otel...)
}

// correlationTransport adds the correlation id of the request context as a header.
type correlationTransport struct {
	base http.RoundTripper
}

// RoundTrip sets X-Correlation-ID when the context has one and the request does not. The request
// is cloned, never changed, as http.RoundTripper requires.
func (t correlationTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if id := correlation.ID(request.Context()); id != "" && request.Header.Get(correlation.Header) == "" {
		request = request.Clone(request.Context())
		request.Header.Set(correlation.Header, id)
	}

	return t.base.RoundTrip(request)
}
