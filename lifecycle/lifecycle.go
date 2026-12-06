// Package lifecycle is the main function of a service: identity, logger and telemetry set up
// once, signals handled, the HTTP server run and shut down gracefully, telemetry flushed last.
//
//	func main() {
//		os.Exit(lifecycle.Main("ledger-service", start))
//	}
package lifecycle

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/guttosm/go-observability/logx"
	"github.com/guttosm/go-observability/otelx"
	"github.com/guttosm/go-observability/servicemeta"
)

// Defaults of the server and the shutdown.
const (
	DefaultPort          = "8080"
	PortEnv              = "SERVER_PORT"
	LogLevelEnv          = "LOG_LEVEL"
	HealthcheckArg       = "healthcheck"
	ReadHeaderTimeout    = 10 * time.Second
	ShutdownTimeout      = 10 * time.Second
	TelemetryFlushPeriod = 5 * time.Second
)

// App is a wired service, ready to serve.
//
// Fields:
//   - Handler (http.Handler): The router.
//   - Port (string): The port. Empty means SERVER_PORT, then 8080.
//   - Cleanup (func()): Releases what the service opened. Runs after the server stopped. Optional.
type App struct {
	Handler http.Handler
	Port    string
	Cleanup func()
}

// Runtime is what Main hands to the start function.
type Runtime struct {
	Info   servicemeta.Info
	Logger *slog.Logger
}

// StartFunc loads the configuration and wires the service. ctx is canceled on SIGINT or SIGTERM,
// so waiting for a dependency can be interrupted. On error, whatever was opened must already be
// released.
type StartFunc func(ctx context.Context, rt Runtime) (*App, error)

// Option changes Main.
type Option func(*options)

type options struct {
	logOptions  []logx.Option
	otelOptions []otelx.Option
}

// WithLogOptions passes options to logx.Setup, such as extra enrichers.
func WithLogOptions(opts ...logx.Option) Option {
	return func(o *options) { o.logOptions = append(o.logOptions, opts...) }
}

// WithTelemetryOptions passes options to otelx.Setup.
func WithTelemetryOptions(opts ...otelx.Option) Option {
	return func(o *options) { o.otelOptions = append(o.otelOptions, opts...) }
}

// Main runs a service and returns the process exit code.
//
// Behavior:
//   - With the argument "healthcheck" it only calls GET /readyz of the running instance and exits:
//     images without a shell use it as their container healthcheck.
//   - Otherwise: reads the identity (servicemeta.FromEnv(service)), installs the JSON logger at
//     LOG_LEVEL, sets up telemetry, starts the service and serves until SIGINT/SIGTERM. The
//     cleanup runs after the server stopped, and telemetry is flushed last.
//
// Returns:
//   - int: 0 after a graceful shutdown, 1 on failure.
func Main(service string, start StartFunc, opts ...Option) int {
	if len(os.Args) > 1 && os.Args[1] == HealthcheckArg {
		if err := Healthcheck(context.Background(), port("")); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			return 1
		}

		return 0
	}

	settings := options{}
	for _, opt := range opts {
		opt(&settings)
	}

	info := servicemeta.FromEnv(service)

	level, levelErr := logx.ParseLevel(os.Getenv(LogLevelEnv))
	logger := logx.Setup(info, append([]logx.Option{logx.WithLevel(level)}, settings.logOptions...)...)

	if levelErr != nil {
		logger.Warn("Invalid LOG_LEVEL, using info", logx.Err(levelErr))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTelemetry, err := otelx.Setup(ctx, info, settings.otelOptions...)
	if err != nil {
		logger.Error("Telemetry setup failed", logx.Err(err))
		return 1
	}

	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), TelemetryFlushPeriod)
		defer cancel()

		if err := shutdownTelemetry(flushCtx); err != nil {
			logger.Warn("Telemetry not flushed", logx.Err(err))
		}
	}()

	if err := Run(ctx, Runtime{Info: info, Logger: logger}, start); err != nil {
		logger.Error("Service stopped with an error", logx.Err(err))
		return 1
	}

	logger.Info("Service exited gracefully")

	return 0
}

// Run starts the service and serves it until ctx is canceled. The cleanup always runs once the
// service started, after the server stopped.
func Run(ctx context.Context, rt Runtime, start StartFunc) error {
	app, err := start(ctx, rt)
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}

	if app.Cleanup != nil {
		defer app.Cleanup()
	}

	return Serve(ctx, app.Handler, port(app.Port))
}

// Serve serves handler on port until ctx is canceled, then gives requests in flight
// ShutdownTimeout to end.
func Serve(ctx context.Context, handler http.Handler, port string) error {
	server := &http.Server{Addr: ":" + port, Handler: handler, ReadHeaderTimeout: ReadHeaderTimeout}

	// A signal during startup still gets the graceful shutdown below, so listening ignores ctx
	listener, err := new(net.ListenConfig).Listen(context.WithoutCancel(ctx), "tcp", server.Addr)
	if err != nil {
		return fmt.Errorf("listen on port %s: %w", port, err)
	}

	stopped := make(chan error, 1)

	go func() { stopped <- server.Serve(listener) }()

	slog.InfoContext(ctx, "Server running", "port", port)

	select {
	case err := <-stopped:
		return fmt.Errorf("server stopped: %w", err)
	case <-ctx.Done():
	}

	slog.InfoContext(ctx, "Shutting down server")

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ShutdownTimeout)
	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}

	return nil
}

// Healthcheck calls GET /readyz on the loopback interface and fails unless it answers 200.
func Healthcheck(ctx context.Context, port string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	url := "http://" + net.JoinHostPort("127.0.0.1", port) + "/readyz"

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}

	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", url, response.Status)
	}

	return nil
}

// port returns explicit, then SERVER_PORT, then DefaultPort.
func port(explicit string) string {
	if explicit != "" {
		return explicit
	}

	if value := os.Getenv(PortEnv); value != "" {
		return value
	}

	return DefaultPort
}
