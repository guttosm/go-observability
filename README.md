# go-observability

Logs, traces, metrics and probes for Go services, the same way in every project. Application
code depends only on the OpenTelemetry API and `log/slog`. Telemetry leaves the process over
OTLP to the Datadog Agent on the node, and logs go to stdout, where the Agent collects them.
Nothing here imports a Datadog SDK.

```go
func run(logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load(config.Options{EnvFile: ".env", LookupEnv: os.LookupEnv, ServiceName: "ledger-service"})
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	logger = logging.Setup(cfg, logging.WithEnrichers(correlation.Enricher()))

	shutdownTelemetry, err := telemetry.Setup(ctx, cfg)
	if err != nil {
		return fmt.Errorf("set up telemetry: %w", err)
	}
	defer flush(shutdownTelemetry)

	router := gin.New()
	router.Use(middleware.Observability(cfg.Service.Name, logger)...)
	health.NewHandler(logger, health.Check("database", pool.Ping)).Register(router)

	return server.Run(ctx, router, server.Config{Addr: ":" + cfg.Server.Port, /* timeouts of cfg.Server */}, logger)
}
```

It is the layout of every service (user-service is the reference): `main` → `run` → `config.Load` →
wiring → `server.Run`. See [examples/basic](examples/basic) for a complete service.

## Packages

Each package has one job and accepts what it uses as a parameter: configuration, logger, tracer
and meter providers, propagator. The globals are only the default, so code built on it can be
tested in parallel.

| Package | What it does |
|---|---|
| `config` | `Load(Options{EnvFile, LookupEnv, ServiceName})` with viper, like the services' own config: the service identity (`DD_SERVICE`, `DD_ENV`, `DD_VERSION`, `DD_GIT_*`), `LOG_LEVEL`, the OTLP endpoints and `OTEL_*` settings, the server port and timeouts. Every invalid setting is reported at once |
| `logging` | slog JSON logger with `service`, `env`, `version`, `trace_id`, `span_id`, `dd.trace_id`, `dd.span_id`; `Enricher` interface for app fields; `logging.Err` writes `error.message` and `error.kind` |
| `telemetry` | `New` builds the tracer and meter providers (OTLP/gRPC to the configured endpoints, delta temporality, resource with unified service tags and git); `Setup` also installs them as globals |
| `server` | `Run(ctx, handler, Config, logger)`: every timeout set, graceful shutdown. `Healthcheck` and `HealthcheckArg` for images without a shell |
| `middleware` | Gin, one file per middleware: `Tracing` (server spans, HTTP RED metrics), `TraceID` (`X-Trace-ID`), `CorrelationID`, `RequestLogger` (Datadog standard attributes), `Recovery`; `Observability` returns them in order |
| `health` | `/healthz`, `/livez`, `/readyz` with a `Checker` interface, checked concurrently |
| `correlation` | `X-Correlation-ID`: context, sanitizing, log enricher |
| `propagation` | W3C trace context and correlation id in and out of message headers |
| `metrics` | Metric conventions and the `Duration` histogram helper |
| `instrumentation/httpclient` | Outgoing HTTP: client spans and metrics, `traceparent` and `X-Correlation-ID` |
| `instrumentation/postgres` | pgx `QueryTracer`: a span per statement inside a trace (no argument values) |
| `instrumentation/kafka` | franz-go: producer and consumer spans, header carrier |
| `instrumentation/mongo` | MongoDB v2 driver command monitor (no document values) |

## Conventions

**Configuration.** `config.Load` reads these from the environment, then a `.env` file, then the defaults. In Kubernetes, the helm-charts `go-service` chart sets them.

| Variable | Example | Purpose |
|---|---|---|
| `DD_SERVICE`, `DD_ENV`, `DD_VERSION` | `ledger-service`, `production`, `sha-1a2b3c4` | Unified service tagging on logs, traces and metrics |
| `DD_GIT_COMMIT_SHA`, `DD_GIT_REPOSITORY_URL` | `1a2b3c4…`, `github.com/guttosm/digital-wallet` | Datadog source code links |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `http://$(DD_AGENT_HOST):4317` | Turns the export on. Unset means nothing is exported. `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` and `..._METRICS_ENDPOINT` override it per signal |
| `OTEL_SDK_DISABLED` | `true` | Exports nothing, whatever the endpoints |
| `OTEL_RESOURCE_ATTRIBUTES` | `team=payments` | Extra resource attributes. These win over the ones above |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `SERVER_PORT`, `SERVER_*_TIMEOUT` | `8080`, `10s` | The HTTP server, as in user-service |

**Metrics**
- Names are dot-separated and namespaced: `payments.transfer.completed`.
- Units follow UCUM: `s`, `By`, `{transfer}`.
- Durations are `metrics.Duration` histograms in seconds.
- Attributes have low cardinality: no ids, emails or free text.

**Logs**
- Log with the request context (`slog.InfoContext(ctx, …)`) so each record carries the trace ids.
- Log errors with `logging.Err(err)`.

**Probes**
- Liveness never checks dependencies.
- Readiness answers `{"status":"ready"}` or `503 {"status":"unavailable","unavailable":[…]}`.

## Tests

```sh
make test-unit         # table-driven, t.Parallel everywhere, -shuffle=on, -race
make test-integration  # + PostgreSQL 17, Apache Kafka 3.9 (MSK's version), MongoDB 8, OTel Collector, via testcontainers
make mocks             # internal/mocks, generated by mockery (.mockery.yml), never hand-written
make lint fmt-check    # the .golangci.yml every Go repository shares
```

`-race` needs cgo. On Windows without gcc, run the tests in Docker:

```sh
docker run --rm -v /var/run/docker.sock:/var/run/docker.sock -e TESTCONTAINERS_HOST_OVERRIDE=host.docker.internal \
  -v "$PWD:/src" -w /src golang:1.27 make test-integration
```

## Versioning

Semver tags, `vX.Y.Z`. Until `v1`, a minor version may change the API.
