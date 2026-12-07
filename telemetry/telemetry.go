// Package telemetry sets up OpenTelemetry for a service: traces and metrics exported over OTLP, the
// W3C propagator, and a resource tagged with the Datadog unified service tags.
//
// Application code only depends on the OpenTelemetry API (otel.Tracer, otel.Meter). Where the data
// goes is decided by the configuration (config.TelemetryConfig, the standard OTEL_* variables); in
// Kubernetes they point at the Datadog Agent on the node, which receives OTLP. Without an endpoint
// nothing is exported, so tests and local runs need nothing.
//
// New builds the providers without touching any global, so it can be injected and tested in
// parallel; Setup is New plus installing them as the OpenTelemetry globals, for main.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/guttosm/go-observability/config"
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
//   - TracerProvider, MeterProvider: the providers to inject, or no-op ones when nothing is exported.
//   - Propagator: W3C trace context and baggage.
//   - Exporting: whether an export is configured.
//   - Shutdown: flushes and stops the providers. Never nil.
type Telemetry struct {
	TracerProvider trace.TracerProvider
	MeterProvider  metric.MeterProvider
	Propagator     propagation.TextMapPropagator
	Exporting      bool
	Shutdown       Shutdown
}

// Option changes New and Setup.
type Option func(*settings)

type settings struct {
	spanExporter   sdktrace.SpanExporter
	metricReader   sdkmetric.Reader
	runtimeMetrics bool
	attributes     []attribute.KeyValue
	errorHandler   func(error)
}

// WithSpanExporter replaces the OTLP span exporter, for tests or another backend. It exports the
// traces even without an endpoint.
func WithSpanExporter(exporter sdktrace.SpanExporter) Option {
	return func(s *settings) { s.spanExporter = exporter }
}

// WithMetricReader replaces the periodic OTLP metric reader, for tests or another backend. It
// exports the metrics even without an endpoint.
func WithMetricReader(reader sdkmetric.Reader) Option {
	return func(s *settings) { s.metricReader = reader }
}

// WithoutRuntimeMetrics turns off the Go runtime metrics (memory, goroutines, GC).
func WithoutRuntimeMetrics() Option {
	return func(s *settings) { s.runtimeMetrics = false }
}

// WithAttributes adds resource attributes to every span and metric.
func WithAttributes(attributes ...attribute.KeyValue) Option {
	return func(s *settings) { s.attributes = append(s.attributes, attributes...) }
}

// WithErrorHandler receives the errors of the export (an agent that cannot be reached). Setup
// installs it as the OpenTelemetry error handler; the default logs a warning with slog.
func WithErrorHandler(handler func(error)) Option {
	return func(s *settings) { s.errorHandler = handler }
}

// New builds the providers without installing them anywhere.
//
// Parameters:
//   - ctx: for creating the exporters.
//   - cfg: the loaded configuration: cfg.Service names everything the service reports, and
//     cfg.Telemetry says where it is exported.
//   - opts: changes to the defaults.
//
// Behavior:
//   - Traces are exported to cfg.Telemetry.TracesEndpoint and metrics to
//     cfg.Telemetry.MetricsEndpoint over OTLP/gRPC, or to the exporter and reader passed as
//     options. A signal with neither gets a no-op provider, and so does everything when
//     cfg.Telemetry.Disabled is set.
//   - The OTLP exporters read the rest of their settings (headers, timeout, compression) from the
//     standard OTEL_EXPORTER_OTLP_* variables.
//   - Metrics use delta temporality for counters and histograms, which is what Datadog stores.
//   - The resource has service.name, service.version, deployment.environment(.name),
//     git.commit.sha and git.repository_url from cfg.Service, host attributes, the WithAttributes
//     ones, then cfg.Telemetry.ResourceAttributes (OTEL_RESOURCE_ATTRIBUTES), which win.
//
// Returns:
//   - *Telemetry: the providers.
//   - error: when an exporter or the resource cannot be created.
func New(ctx context.Context, cfg *config.Config, opts ...Option) (*Telemetry, error) {
	s := newSettings(opts)

	telemetry := &Telemetry{
		TracerProvider: tracenoop.NewTracerProvider(),
		MeterProvider:  metricnoop.NewMeterProvider(),
		Propagator:     propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}),
		Shutdown:       func(context.Context) error { return nil },
	}

	if cfg.Telemetry.Disabled {
		return telemetry, nil
	}

	spanExporter, err := newSpanExporter(ctx, cfg.Telemetry, s)
	if err != nil {
		return nil, err
	}

	metricReader, err := newMetricReader(ctx, cfg.Telemetry, s)
	if err != nil {
		return nil, errors.Join(err, shutdownExporter(ctx, spanExporter))
	}

	if spanExporter == nil && metricReader == nil {
		return telemetry, nil
	}

	res, err := newResource(ctx, cfg, s)
	if err != nil {
		return nil, errors.Join(err, shutdownExporter(ctx, spanExporter), shutdownReader(ctx, metricReader))
	}

	var shutdowns []func(context.Context) error

	if spanExporter != nil {
		tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithBatcher(spanExporter), sdktrace.WithResource(res))
		telemetry.TracerProvider = tracerProvider
		shutdowns = append(shutdowns, tracerProvider.Shutdown)
	}

	if metricReader != nil {
		meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(metricReader), sdkmetric.WithResource(res))
		telemetry.MeterProvider = meterProvider
		shutdowns = append(shutdowns, meterProvider.Shutdown)

		if s.runtimeMetrics {
			if err := runtime.Start(runtime.WithMeterProvider(meterProvider)); err != nil {
				s.errorHandler(fmt.Errorf("start the Go runtime metrics: %w", err))
			}
		}
	}

	telemetry.Exporting = true
	telemetry.Shutdown = func(ctx context.Context) error {
		errs := make([]error, 0, len(shutdowns))
		for _, shutdown := range shutdowns {
			errs = append(errs, shutdown(ctx))
		}

		return errors.Join(errs...)
	}

	return telemetry, nil
}

// newSpanExporter returns the exporter of the options, an OTLP exporter to the traces endpoint,
// or nil when there is neither.
func newSpanExporter(ctx context.Context, cfg config.TelemetryConfig, s settings) (sdktrace.SpanExporter, error) {
	if s.spanExporter != nil {
		return s.spanExporter, nil
	}

	if cfg.TracesEndpoint == "" {
		return nil, nil // no endpoint: nothing to export, not an error
	}

	exporter, err := otlptracegrpc.New(ctx, otlptracegrpc.WithEndpointURL(cfg.TracesEndpoint))
	if err != nil {
		return nil, fmt.Errorf("create the OTLP trace exporter: %w", err)
	}

	return exporter, nil
}

// newMetricReader returns the reader of the options, a periodic reader of an OTLP exporter to
// the metrics endpoint, or nil when there is neither.
func newMetricReader(ctx context.Context, cfg config.TelemetryConfig, s settings) (sdkmetric.Reader, error) {
	if s.metricReader != nil {
		return s.metricReader, nil
	}

	if cfg.MetricsEndpoint == "" {
		return nil, nil // no endpoint: nothing to export, not an error
	}

	exporter, err := otlpmetricgrpc.New(ctx,
		otlpmetricgrpc.WithEndpointURL(cfg.MetricsEndpoint),
		otlpmetricgrpc.WithTemporalitySelector(DeltaTemporality),
	)
	if err != nil {
		return nil, fmt.Errorf("create the OTLP metric exporter: %w", err)
	}

	return sdkmetric.NewPeriodicReader(exporter), nil
}

func shutdownExporter(ctx context.Context, exporter sdktrace.SpanExporter) error {
	if exporter == nil {
		return nil
	}

	return exporter.Shutdown(ctx)
}

func shutdownReader(ctx context.Context, reader sdkmetric.Reader) error {
	if reader == nil {
		return nil
	}

	return reader.Shutdown(ctx)
}

// Setup is New, then installs the providers, the propagator and the error handler as the
// OpenTelemetry globals, which instrumentation without explicit providers uses.
//
// Parameters:
//   - ctx: as for New.
//   - cfg: as for New.
//   - opts: as for New.
//
// Returns:
//   - Shutdown: flushes and stops. A no-op when nothing is exported.
//   - error: as New.
func Setup(ctx context.Context, cfg *config.Config, opts ...Option) (Shutdown, error) {
	telemetry, err := New(ctx, cfg, opts...)
	if err != nil {
		return nil, err
	}

	otel.SetTextMapPropagator(telemetry.Propagator)

	if telemetry.Exporting {
		otel.SetErrorHandler(otel.ErrorHandlerFunc(newSettings(opts).errorHandler))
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

func newSettings(opts []Option) settings {
	s := settings{runtimeMetrics: true, errorHandler: logWarning}
	for _, opt := range opts {
		opt(&s)
	}

	return s
}

// newResource describes the service. OTEL_RESOURCE_ATTRIBUTES come last so they win.
func newResource(ctx context.Context, cfg *config.Config, s settings) (*resource.Resource, error) {
	info := cfg.Service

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

	attrs = append(attrs, s.attributes...)

	for _, key := range slices.Sorted(maps.Keys(cfg.Telemetry.ResourceAttributes)) {
		attrs = append(attrs, attribute.String(key, cfg.Telemetry.ResourceAttributes[key]))
	}

	res, err := resource.New(ctx,
		resource.WithAttributes(attrs...),
		resource.WithTelemetrySDK(),
		resource.WithHost(),
	)
	if err != nil {
		return nil, fmt.Errorf("describe the service for OpenTelemetry: %w", err)
	}

	return res, nil
}
