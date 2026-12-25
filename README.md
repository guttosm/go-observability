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
| `logging` | slog JSON logger with `service`, `env`, `version`, `trace_id`, `span_id`, `dd.trace_id`, `dd.span_id`; `Enricher` interface for app fields; `logging.Err` writes `error.message` and `error.kind`; `Decision` and `DependencyFailure` write the lines that explain a request; a redaction guard masks the value of keys such as `password` or `email` |
| `telemetry` | `New` builds the tracer and meter providers (OTLP/gRPC to the configured endpoints, delta temporality, resource with unified service tags and git); `Setup` also installs them as globals |
| `server` | `Run(ctx, handler, Config, logger)`: every timeout set, graceful shutdown. `Healthcheck` and `HealthcheckArg` for images without a shell |
| `middleware` | Gin, one file per middleware: `Tracing` (server spans, HTTP RED metrics), `TraceID` (`X-Trace-ID`), `CorrelationID`, `RequestLogger` (Datadog standard attributes, the outcome of the request and, on request, its shape), `Recovery`; `Observability` returns them in order. `Fail` and `SetOutcome` record why a request failed |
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

- Log names, never values: see [What a request line carries](#what-a-request-line-carries).

**Probes**
- Liveness never checks dependencies.
- Readiness answers `{"status":"ready"}` or `503 {"status":"unavailable","unavailable":[…]}`.
- A failed readiness check is logged as a warning with `dependency.name`, `error.message` and `error.kind`.

## What a request line carries

`RequestLogger` writes one record per request, with the message `HTTP request`. It says what was
asked, what was answered and, when the request failed, why. It never holds a value taken from a
request or response body: **names, never values**. A rejected field is its name and the rule it
broke; a body is the names of its fields.

```json
{"level":"WARN","msg":"HTTP request","service":"user-service",
 "http":{"method":"POST","route":"/signup","status_code":400,"url_details":{"path":"/signup"},
         "request":{"content_type":"application/json","body_bytes":96,"fields":["email","password"]},
         "response":{"body_bytes":27}},
 "duration":412345,"network":{"client":{"ip":"203.0.113.7"}},
 "error":{"code":"invalid_request","kind":"validation","message":"email: email; password: min=8",
          "fields":["email:email","password:min=8"]},
 "trace_id":"…","dd.trace_id":"…","correlation_id":"…"}
```

| Attribute | When | What |
|---|---|---|
| `http.method`, `http.route`, `http.status_code` | always | The request and its answer. The route is the pattern (`/users/:id`), empty when no route matched |
| `http.url_details.path` | always | The path as the client sent it, or what `WithPathSanitizer` made of it |
| `duration` | always | Nanoseconds |
| `network.client.ip` | always | The client, as gin resolves it |
| `service`, `env`, `version`, `trace_id`, `span_id`, `dd.trace_id`, `dd.span_id`, `correlation_id` | always | Added by the logger and its enrichers |
| `error.code` | outcome | The stable code the client received: `invalid_credentials` |
| `error.kind` | status ≥ 400 | `validation`, `authentication`, `authorization`, `not_found`, `conflict`, `rate_limited`, `dependency` or `internal`: the kind of the outcome, or else `KindFromStatus` |
| `error.message` | outcome | The rejected fields (`email: required; password: min=8`), else the reason, else the code. Built from the outcome only |
| `error.fields` | outcome with fields | `["email:required","password:min=8"]` |
| `error.cause` | outcome, status ≥ 500 | The message of the last `c.Errors` entry, to debug a failure of the service |
| `error.message` | no outcome | `c.Errors.String()`, as before. Record an outcome instead: this text may quote the request |
| `http.request.content_type` | shape | The media type, without its parameters |
| `http.request.body_bytes` | shape | Bytes of the body the handlers read, or the `Content-Length` when they read nothing |
| `http.request.fields` | shape | Names of the top-level keys of a JSON object (`application/json`, `+json`) or of a form body, sorted, without duplicates |
| `http.request.fields_truncated` | shape | `true` when the body is longer than the bytes looked at, or has more names than the cap |
| `http.request.query_keys`, `http.request.query_keys_truncated` | shape | Names of the query parameters, same rules |
| `http.response.body_bytes` | shape | Bytes of the response body |
| anything else | `AddLogAttrs` | What the application adds: internal identifiers only (`usr.id`, `client.id`) |

The level follows the status: error for 5xx, warn for 4xx, info otherwise.

### The outcome contract

```go
middleware.UseJSONFieldNames() // once, at start: fields are named as the client sends them (json tag, else form tag)

var body signupRequest
if err := c.ShouldBindJSON(&body); err != nil {
	middleware.Fail(c, http.StatusBadRequest, middleware.Outcome{Code: "invalid_request"}, err)
	c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
	return
}

if locked {
	middleware.Fail(c, http.StatusUnauthorized, middleware.Outcome{Code: "invalid_credentials", Reason: "account_locked"}, nil)
	c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid_credentials"})
	return
}
```

- **Every failure calls `middleware.Fail`** (or `SetOutcome`), whatever its status. `Fail` records the
  outcome and aborts the handlers that follow. The application writes its own status and body.
- **`c.Error` is for a status of 500 and above only.** otelgin marks the server span as failed
  whenever `c.Errors` is not empty, whatever the status, so a 400 or a 401 recorded with `c.Error`
  counts as an error of the service in APM. `Fail` calls `c.Error(err)` only for 5xx; for a client
  error the span stays unset and the reason is on the request line.
- An `Outcome` holds names the service defines: `Code` (what the client received), `Kind` (empty
  means `KindFromStatus`), `Reason` (a short machine-readable reason, never free text) and `Fields`.
- `Fail` fills `Fields` from the bind error for a validation failure. `ValidationFields(err)` does it
  on its own: validator errors become `field` + `rule` (`min=8`, the parameter comes from the struct
  tag), a value of the wrong JSON type is `type` on its top-level field, and a body that cannot be
  read is `body` with `malformed_json`, `empty` or `too_large`. The element of a list or of a map is
  written `items[]`: an index says little, and the key of a map is a value of the request. Bind
  bodies to structs: the keys of a body bound to a map are data, not field names.

```mermaid
flowchart LR
    H["handler answers an error"] --> F["middleware.Fail(c, status, outcome, err)"]
    F --> O["outcome in the gin context"]
    F -->|"status >= 500 only"| E["c.Error(err)"]
    O --> L["request line: error.code, error.kind, error.message, error.fields"]
    E --> C["request line: error.cause"]
    E --> S["server span marked as failed"]
```

### The shape of a request

`middleware.WithRequestShape()` is off by default. It does not read the body: it wraps it, so what
the handlers read is also copied, up to a limit, into a pooled buffer; after the handlers ran, the
copy is walked for the keys at depth one and given back to the pool. No value is decoded or kept, a
body nobody read has no fields, and probe paths are not inspected.

| Cap | Default | `RequestShapeLimits` |
|---|---|---|
| Bytes of the body looked at | 64 KiB | `MaxBytes` |
| Names in `fields`, and in `query_keys` | 32 | `MaxNames` |
| Length of a name | 64 | `MaxNameLength` |

```go
router.Use(middleware.Observability(cfg.Service.Name, logger, middleware.WithRequestShape())...)
// or: middleware.WithRequestShapeLimits(middleware.RequestShapeLimits{MaxBytes: 8 << 10})
```

A name is something the client chose, so it is sanitized: every character outside `[A-Za-z0-9_.-]`
is written `?`. Do not turn the shape on for an endpoint whose keys are themselves data, such as a
map from a document number to something.

### The path

The path is the one value of the request the line always carries, and the only trace of a URL that
matched no route. A service whose paths hold personal data (a document number typed into a URL
that answers 404) masks it:

```go
router.Use(middleware.Observability(cfg.Service.Name, logger,
	middleware.WithPathSanitizer(middleware.MaskDigits(6)))...)
// /customers/52998224725/orders/12 is logged as /customers/***********/orders/12
```

- `MaskDigits(minRun)` replaces every run of at least `minRun` ASCII digits by as many `*`. The
  length is kept: it tells a document of ten digits from one of eleven, and nothing about whose it
  is. A path with no such run is returned as it is, without allocating.
- A formatted number is several short runs: `529.982.247-25` under `MaskDigits(3)` keeps its last
  two digits. Use `MaskDigits(1)` where clients may send formatted numbers.
- `WithPathSanitizer` takes any `func(c *gin.Context, path string) string`. It runs after the
  handlers, so it may use `c.FullPath()`.
- **It changes the log only.** The server span still carries the path as it was sent in `url.path`,
  and the query in `url.query` (otelgin redacts the values of a few signature parameters, nothing
  else). The span name and the metrics use the route pattern. Mask the span attributes where spans
  are processed, such as a processor of the OpenTelemetry Collector.

### The lines that explain it

```go
// What the service decided: evt.name, evt.outcome, evt.reason. Info for a success, warn otherwise.
logging.Decision(ctx, logger, "login", logging.OutcomeFailure, "account_locked", slog.Group("usr", slog.String("id", id)))

// A failed call to a dependency: dependency.name, dependency.operation, duration, error.kind, error.message.
logging.DependencyFailure(ctx, logger, "postgres", "insert_user", time.Since(start), err)

// More attributes on the request line, once the caller is known. Internal identifiers only.
middleware.AddLogAttrs(c, slog.Group("usr", slog.String("id", id)))
```

`DependencyFailure` writes `error.kind` as `timeout` (a deadline or a network timeout), `canceled`
(a canceled context) or the Go type of the error. Its `error.message` is the message of the error:
do not pass an error built from values of the request.

### Redaction

The logger masks the value of an attribute whose key names a secret or personal data, as
`[REDACTED]`. It is on by default.

- Deny words: `password`, `passwd`, `secret`, `token`, `authorization`, `cookie`, `api_key`, `apikey`,
  `cpf`, `email`, `ssn`, `card_number`. `logging.WithRedaction("pix_key")` adds more.
- A key is compared in lower case and split into words on `_`, `.` and `-`. It is denied when a deny
  word is the whole key or one of its words: `refresh_token`, `user.email`, `client_secret` and
  `X-Api-Key` are masked.
- Unless its last word is `hmac`, `id`, `type`, `count`, `bytes`, `ttl`, `expires` or `length`:
  `email_hmac`, `token_type` and `token_id` pass.
- It applies at any depth: in groups, on derived loggers (`With`, `WithGroup`) and in what a
  `slog.LogValuer` returns.
- `logging.WithAllowedKeys("email_template")` exempts a key; `logging.WithoutRedaction()` turns the
  guard off.

It is a guard against a mistake, not a licence to log secrets: it sees keys, not what a value holds.
A secret in a message, under another key (`accessToken` is one word), or inside a struct logged with
`slog.Any` is not masked.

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
