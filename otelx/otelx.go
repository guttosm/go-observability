// Package otelx sets up OpenTelemetry for a service: traces and metrics exported over OTLP, the
// W3C propagator, and a resource tagged with the Datadog unified service tags.
//
// Application code only depends on the OpenTelemetry API (otel.Tracer, otel.Meter). Where the data
// goes is decided by the standard OTEL_* variables; in Kubernetes they point at the Datadog Agent
// on the node, which receives OTLP. Without an endpoint nothing is exported, so tests and local
// runs need nothing.
//
// New builds the providers without touching any global, so it can be injected and tested in
// parallel; Setup is New plus installing them as the OpenTelemetry globals, for main.
package otelx

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/guttosm/go-observability/servicemeta"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// Environment variables read, as the OpenTelemetry specification names them.
const (
	EnvEndpoint           = "OTEL_EXPORTER_OTLP_ENDPOINT"
	EnvTracesEndpoint     = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	EnvSDKDisabled        = "OTEL_SDK_DISABLED"
	EnvResourceAttributes = "OTEL_RESOURCE_ATTRIBUTES"
	EnvServiceName        = "OTEL_SERVICE_NAME"
)

// Resource attribute keys Datadog reads that the semconv package does not name.
const (
	// AttrDeploymentEnvironment is the older key of the environment; Datadog maps both.
	AttrDeploymentEnvironment = "deployment.environment"
	// AttrGitCommitSHA links spans to the source code in Datadog.
	AttrGitCommitSHA = "git.commit.sha"
	// AttrGitRepositoryURL names the repository of the source code in Datadog.
	AttrGitRepositoryURL = "git.repository_url"
)

// Shutdown flushes what was not exported yet and stops the exporters.
type Shutdown func(ctx context.Context) error

// Telemetry is what New built.
//
// Fields:
//   - TracerProvider, MeterProvider: The providers to inject, or no-op ones when nothing is exported.
//   - Propagator: W3C trace context and baggage.
//   - Exporting (bool): Whether an export is configured.
//   - Shutdown (Shutdown): Flushes and stops the providers. Never nil.
type Telemetry struct {
	TracerProvider trace.TracerProvider
	MeterProvider  metric.MeterProvider
	Propagator     propagation.TextMapPropagator
	Exporting      bool
	Shutdown       Shutdown
}

// Option changes New and Setup.
type Option func(*config)

type config struct {
	spanExporter   sdktrace.SpanExporter
	metricReader   sdkmetric.Reader
	runtimeMetrics bool
	force          bool
	attributes     []attribute.KeyValue
	lookup         servicemeta.Lookup
	errorHandler   func(error)
}

// WithSpanExporter replaces the OTLP span exporter, for tests or another backend. It turns the
// export on even without an endpoint.
func WithSpanExporter(exporter sdktrace.SpanExporter) Option {
	return func(c *config) { c.spanExporter, c.force = exporter, true }
}

// WithMetricReader replaces the periodic OTLP metric reader, for tests or another backend. It
// turns the export on even without an endpoint.
func WithMetricReader(reader sdkmetric.Reader) Option {
	return func(c *config) { c.metricReader, c.force = reader, true }
}

// WithoutRuntimeMetrics turns off the Go runtime metrics (memory, goroutines, GC).
func WithoutRuntimeMetrics() Option {
	return func(c *config) { c.runtimeMetrics = false }
}

// WithAttributes adds resource attributes to every span and metric.
func WithAttributes(attributes ...attribute.KeyValue) Option {
	return func(c *config) { c.attributes = append(c.attributes, attributes...) }
}

// WithLookup reads the OTEL_* variables through lookup instead of the process environment.
// The OTLP exporters still read their own settings from the process environment.
func WithLookup(lookup servicemeta.Lookup) Option {
	return func(c *config) { c.lookup = lookup }
}

// WithErrorHandler receives the errors of the export (an agent that cannot be reached). Setup
// installs it as the OpenTelemetry error handler; the default logs a warning with slog.
func WithErrorHandler(handler func(error)) Option {
	return func(c *config) { c.errorHandler = handler }
}

// Enabled reports whether lookup asks for an OTLP export: an endpoint is set and
// OTEL_SDK_DISABLED is not true.
func Enabled(lookup servicemeta.Lookup) bool {
	if strings.EqualFold(strings.TrimSpace(lookup(EnvSDKDisabled)), "true") {
		return false
	}

	return endpoint(lookup) != ""
}

// New builds the providers without installing them anywhere.
//
// Parameters:
//   - ctx (context.Context): For creating the exporters.
//   - info (servicemeta.Info): The identity of everything the service reports.
//   - opts (...Option): Changes to the defaults.
//
// Behavior:
//   - Without an export (no endpoint, OTEL_SDK_DISABLED=true and no exporter passed) the providers
//     are no-ops and Shutdown does nothing.
//   - Metrics use delta temporality for counters and histograms, which is what Datadog stores.
//   - The resource has service.name, service.version, deployment.environment(.name),
//     git.commit.sha and git.repository_url from info, host attributes, then
//     OTEL_RESOURCE_ATTRIBUTES and OTEL_SERVICE_NAME, which win.
//
// Returns:
//   - *Telemetry: The providers.
//   - error: When an exporter or the resource cannot be created.
func New(ctx context.Context, info servicemeta.Info, opts ...Option) (*Telemetry, error) {
	cfg := newConfig(opts)

	telemetry := &Telemetry{
		TracerProvider: tracenoop.NewTracerProvider(),
		MeterProvider:  metricnoop.NewMeterProvider(),
		Propagator:     propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}),
		Shutdown:       func(context.Context) error { return nil },
	}

	if !cfg.force && !Enabled(cfg.lookup) {
		return telemetry, nil
	}

	res, err := newResource(ctx, info, cfg)
	if err != nil {
		return nil, err
	}

	spanExporter := cfg.spanExporter
	if spanExporter == nil {
		if spanExporter, err = otlptracegrpc.New(ctx); err != nil {
			return nil, fmt.Errorf("create the OTLP trace exporter: %w", err)
		}
	}

	metricReader := cfg.metricReader
	if metricReader == nil {
		exporter, err := otlpmetricgrpc.New(ctx, otlpmetricgrpc.WithTemporalitySelector(DeltaTemporality))
		if err != nil {
			return nil, errors.Join(fmt.Errorf("create the OTLP metric exporter: %w", err), spanExporter.Shutdown(ctx))
		}

		metricReader = sdkmetric.NewPeriodicReader(exporter)
	}

	tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithBatcher(spanExporter), sdktrace.WithResource(res))
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(metricReader), sdkmetric.WithResource(res))

	if cfg.runtimeMetrics {
		if err := runtime.Start(runtime.WithMeterProvider(meterProvider)); err != nil {
			cfg.errorHandler(fmt.Errorf("start the Go runtime metrics: %w", err))
		}
	}

	telemetry.TracerProvider = tracerProvider
	telemetry.MeterProvider = meterProvider
	telemetry.Exporting = true
	telemetry.Shutdown = func(ctx context.Context) error {
		return errors.Join(tracerProvider.Shutdown(ctx), meterProvider.Shutdown(ctx))
	}

	return telemetry, nil
}

// Setup is New, then installs the providers, the propagator and the error handler as the
// OpenTelemetry globals, which instrumentation without explicit providers uses.
//
// Returns:
//   - Shutdown: Flushes and stops. A no-op when nothing is exported.
//   - error: As New.
func Setup(ctx context.Context, info servicemeta.Info, opts ...Option) (Shutdown, error) {
	telemetry, err := New(ctx, info, opts...)
	if err != nil {
		return nil, err
	}

	otel.SetTextMapPropagator(telemetry.Propagator)

	if telemetry.Exporting {
		otel.SetErrorHandler(otel.ErrorHandlerFunc(newConfig(opts).errorHandler))
		otel.SetTracerProvider(telemetry.TracerProvider)
		otel.SetMeterProvider(telemetry.MeterProvider)
	}

	return telemetry.Shutdown, nil
}

// DeltaTemporality is the temporality Datadog prefers: delta for counters and histograms,
// cumulative for up-down counters, whose value is a level and not a rate.
func DeltaTemporality(kind sdkmetric.InstrumentKind) metricdata.Temporality {
	switch kind {
	case sdkmetric.InstrumentKindUpDownCounter, sdkmetric.InstrumentKindObservableUpDownCounter:
		return metricdata.CumulativeTemporality
	case sdkmetric.InstrumentKindCounter, sdkmetric.InstrumentKindHistogram,
		sdkmetric.InstrumentKindObservableCounter, sdkmetric.InstrumentKindObservableGauge,
		sdkmetric.InstrumentKindGauge:
		return metricdata.DeltaTemporality
	default:
		return metricdata.DeltaTemporality
	}
}

func newConfig(opts []Option) config {
	cfg := config{runtimeMetrics: true, lookup: os.Getenv, errorHandler: logWarning}
	for _, opt := range opts {
		opt(&cfg)
	}

	return cfg
}

// newResource describes the service. The OTEL_* variables come last so they win over info.
func newResource(ctx context.Context, info servicemeta.Info, cfg config) (*resource.Resource, error) {
	attrs := []attribute.KeyValue{semconv.ServiceName(info.Name)}

	if info.Version != "" {
		attrs = append(attrs, semconv.ServiceVersion(info.Version))
	}

	if info.Env != "" {
		attrs = append(attrs, semconv.DeploymentEnvironmentName(info.Env), attribute.String(AttrDeploymentEnvironment, info.Env))
	}

	if info.CommitSHA != "" {
		attrs = append(attrs, attribute.String(AttrGitCommitSHA, info.CommitSHA))
	}

	if info.RepositoryURL != "" {
		attrs = append(attrs, attribute.String(AttrGitRepositoryURL, info.RepositoryURL))
	}

	attrs = append(attrs, cfg.attributes...)

	fromEnv, err := envAttributes(cfg.lookup)
	if err != nil {
		return nil, err
	}

	res, err := resource.New(ctx,
		resource.WithAttributes(append(attrs, fromEnv...)...),
		resource.WithTelemetrySDK(),
		resource.WithHost(),
	)
	if err != nil {
		return nil, fmt.Errorf("describe the service for OpenTelemetry: %w", err)
	}

	return res, nil
}

// errInvalidResourceAttributes reports an OTEL_RESOURCE_ATTRIBUTES entry that is not key=value.
var errInvalidResourceAttributes = errors.New("invalid " + EnvResourceAttributes)

// envAttributes parses OTEL_RESOURCE_ATTRIBUTES (comma-separated key=value, values URL-encoded)
// and OTEL_SERVICE_NAME, as the specification defines them.
func envAttributes(lookup servicemeta.Lookup) ([]attribute.KeyValue, error) {
	var attrs []attribute.KeyValue

	for entry := range strings.SplitSeq(lookup(EnvResourceAttributes), ",") {
		if strings.TrimSpace(entry) == "" {
			continue
		}

		key, value, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(key) == "" {
			return nil, fmt.Errorf("%w: %q", errInvalidResourceAttributes, entry)
		}

		decoded, err := url.PathUnescape(strings.TrimSpace(value))
		if err != nil {
			return nil, fmt.Errorf("%w: %q: %w", errInvalidResourceAttributes, entry, err)
		}

		attrs = append(attrs, attribute.String(strings.TrimSpace(key), decoded))
	}

	if name := strings.TrimSpace(lookup(EnvServiceName)); name != "" {
		attrs = append(attrs, semconv.ServiceName(name))
	}

	return attrs, nil
}

// endpoint returns where the traces are exported.
func endpoint(lookup servicemeta.Lookup) string {
	if value := strings.TrimSpace(lookup(EnvTracesEndpoint)); value != "" {
		return value
	}

	return strings.TrimSpace(lookup(EnvEndpoint))
}
