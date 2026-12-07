// Package server runs the HTTP server of the service and shuts it down gracefully.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// Config holds the address and the timeouts of the HTTP server.
//
// Fields:
//   - Addr: the address to listen on, such as ":8080" (every interface). ":0" picks a free port.
//   - ReadHeaderTimeout: how long a client may take to send the request headers.
//   - ReadTimeout: how long a client may take to send the whole request.
//   - WriteTimeout: how long the server may take to write the response.
//   - IdleTimeout: how long a keep-alive connection may wait for the next request.
//   - ShutdownTimeout: how long the requests in flight have to end when the server stops.
type Config struct {
	Addr              string
	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
	ShutdownTimeout   time.Duration
}

// Run serves HTTP requests until ctx is cancelled, then shuts the server down gracefully.
//
// Parameters:
//   - ctx: cancelled when the process must stop (see signal.NotifyContext).
//   - handler: the router.
//   - cfg: the address and the timeouts.
//   - logger: where the start and the shutdown are logged.
//
// Behavior:
//   - Blocks until the server has stopped, so what follows it in the caller is the cleanup.
//   - A port that cannot be listened on is returned as an error right away. The process is never
//     ended from here: the caller releases what it holds and decides the exit code.
//   - When ctx is cancelled no new connection is accepted, and the requests in flight have
//     cfg.ShutdownTimeout to end.
//
// Returns:
//   - error: nil after a graceful shutdown. An error if the server could not listen, stopped on
//     its own, or had to cut requests short.
func Run(ctx context.Context, handler http.Handler, cfg Config, logger *slog.Logger) error {
	return run(ctx, handler, cfg, logger, nil)
}

func run(ctx context.Context, handler http.Handler, cfg Config, logger *slog.Logger, listener net.Listener) error {
	srv := newHTTPServer(handler, cfg)

	listener, stopped, err := start(ctx, srv, listener)
	if err != nil {
		return err
	}

	logger.InfoContext(ctx, "server started", "addr", listener.Addr().String())

	select {
	case err := <-stopped:
		// Serve only returns on its own when it can no longer accept connections.
		return fmt.Errorf("server stopped: %w", err)
	case <-ctx.Done():
	}

	logger.InfoContext(ctx, "shutting down server", "timeout", cfg.ShutdownTimeout.String())

	shutdownErr := shutdown(ctx, srv, cfg.ShutdownTimeout)
	if serveErr := <-stopped; serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return fmt.Errorf("server stopped: %w", serveErr)
	}
	if shutdownErr != nil {
		return shutdownErr
	}

	logger.InfoContext(ctx, "server stopped gracefully")

	return nil
}

// newHTTPServer builds the http.Server with every timeout set.
func newHTTPServer(handler http.Handler, cfg Config) *http.Server {
	return &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
	}
}

// start listens on the server address and serves in the background.
//
// Listening does not follow ctx: a signal that arrives during startup still gets the graceful
// shutdown in Run.
//
// Returns:
//   - net.Listener: the open listener.
//   - <-chan error: receives what Serve returned once it stops on its own.
//   - error: when the address cannot be listened on.
func start(ctx context.Context, srv *http.Server, listener net.Listener) (net.Listener, <-chan error, error) {
	if listener == nil {
		var err error
		listener, err = new(net.ListenConfig).Listen(context.WithoutCancel(ctx), "tcp", srv.Addr)
		if err != nil {
			return nil, nil, fmt.Errorf("listen on %s: %w", srv.Addr, err)
		}
	}

	stopped := make(chan error, 1)

	go func() { stopped <- srv.Serve(listener) }()

	return listener, stopped, nil
}

// shutdown stops accepting connections and waits up to timeout for the requests in flight.
func shutdown(ctx context.Context, srv *http.Server, timeout time.Duration) error {
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		// Close the connections that did not finish in time.
		closeErr := srv.Close()

		return fmt.Errorf("server forced to shut down: %w", errors.Join(err, closeErr))
	}

	return nil
}
