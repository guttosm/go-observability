// Command basic is the smallest service wired with go-observability: JSON logs with the unified
// service tags and trace ids, traces and RED metrics over OTLP, correlation ids, probes and a
// graceful shutdown. It has the layout of every service: main, run, the configuration, the
// wiring, then server.Run.
//
//	DD_SERVICE=basic DD_ENV=local OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4317 go run ./examples/basic
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/guttosm/go-observability/config"
	"github.com/guttosm/go-observability/correlation"
	"github.com/guttosm/go-observability/logging"
	"github.com/guttosm/go-observability/server"
	"github.com/guttosm/go-observability/telemetry"
)

// serviceName names the service when neither DD_SERVICE nor OTEL_SERVICE_NAME is set.
const serviceName = "basic"

// errNotTranslated is the cause of the 503 of POST /greetings.
var errNotTranslated = errors.New("greeting: language not translated")

// telemetryFlushTimeout bounds the last export of traces and metrics, after the server stopped.
const telemetryFlushTimeout = 5 * time.Second

// main is the entry point of the service. Its exit code is 1 when the service could not start
// or did not stop cleanly.
func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	if len(os.Args) > 1 && os.Args[1] == server.HealthcheckArg {
		if err := healthcheck(); err != nil {
			logger.Error("healthcheck failed", logging.Err(err))
			os.Exit(1)
		}
		return
	}

	if err := run(logger); err != nil {
		logger.Error(serviceName+" stopped with an error", logging.Err(err))
		os.Exit(1)
	}
}

// run loads the configuration, sets up the logs and the telemetry, wires the service and serves
// until SIGINT or SIGTERM. The telemetry is flushed after the server stopped.
func run(logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load(config.Options{EnvFile: ".env", LookupEnv: os.LookupEnv, ServiceName: serviceName})
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	logger = logging.Setup(cfg, logging.WithEnrichers(correlation.Enricher()))

	shutdownTelemetry, err := telemetry.Setup(ctx, cfg)
	if err != nil {
		return fmt.Errorf("set up telemetry: %w", err)
	}
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), telemetryFlushTimeout)
		defer cancel()

		if err := shutdownTelemetry(flushCtx); err != nil {
			logger.Warn("telemetry not flushed", logging.Err(err))
		}
	}()

	router, cleanup, err := initializeApp(cfg, logger)
	if err != nil {
		return fmt.Errorf("initialize application: %w", err)
	}
	defer cleanup()

	return server.Run(ctx, router, server.Config{
		Addr:              ":" + cfg.Server.Port,
		ReadHeaderTimeout: cfg.Server.ReadHeaderTimeout,
		ReadTimeout:       cfg.Server.ReadTimeout,
		WriteTimeout:      cfg.Server.WriteTimeout,
		IdleTimeout:       cfg.Server.IdleTimeout,
		ShutdownTimeout:   cfg.Server.ShutdownTimeout,
	}, logger)
}

// healthcheck checks the instance already running: the container healthcheck of an image
// without a shell.
func healthcheck() error {
	cfg, err := config.Load(config.Options{EnvFile: ".env", LookupEnv: os.LookupEnv, ServiceName: serviceName})
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	return server.Healthcheck(context.Background(), cfg.Server.Port)
}
