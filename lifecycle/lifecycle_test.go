package lifecycle_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/guttosm/go-observability/lifecycle"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func freePort(t *testing.T) string {
	t.Helper()

	listener, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	defer func() { _ = listener.Close() }()

	addr, ok := listener.Addr().(*net.TCPAddr)
	require.True(t, ok)

	return strconv.Itoa(addr.Port)
}

func TestRun(t *testing.T) {
	t.Parallel()

	errStart := errors.New("boom")

	tests := []struct {
		name        string
		startErr    error
		cleanup     bool
		wantErr     error
		wantCleanup bool
	}{
		{name: "serves then cleans up on shutdown", cleanup: true, wantCleanup: true},
		{name: "no cleanup is fine", cleanup: false},
		{name: "start error is returned", startErr: errStart, wantErr: errStart},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			port := freePort(t)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)

			var cleaned atomic.Bool

			start := func(context.Context, lifecycle.Runtime) (*lifecycle.App, error) {
				if tt.startErr != nil {
					return nil, tt.startErr
				}

				app := &lifecycle.App{
					Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }),
					Port:    port,
				}
				if tt.cleanup {
					app.Cleanup = func() { cleaned.Store(true) }
				}

				return app, nil
			}

			done := make(chan error, 1)

			go func() { done <- lifecycle.Run(ctx, lifecycle.Runtime{}, start) }()

			if tt.startErr == nil {
				require.Eventually(t, func() bool { return lifecycle.Healthcheck(context.Background(), port) == nil }, 5*time.Second, 20*time.Millisecond)
				cancel()
			}

			select {
			case err := <-done:
				assert.ErrorIs(t, err, tt.wantErr)
			case <-time.After(15 * time.Second):
				t.Fatal("Run did not return")
			}

			assert.Equal(t, tt.wantCleanup, cleaned.Load())
		})
	}
}

func TestServeFailsOnBusyPort(t *testing.T) {
	t.Parallel()

	tests := []struct{ name string }{{name: "port already in use"}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			busy, err := new(net.ListenConfig).Listen(context.Background(), "tcp", ":0")
			require.NoError(t, err)

			defer func() { _ = busy.Close() }()

			addr, ok := busy.Addr().(*net.TCPAddr)
			require.True(t, ok)

			err = lifecycle.Serve(context.Background(), http.NotFoundHandler(), strconv.Itoa(addr.Port))
			assert.ErrorContains(t, err, "listen on port")
		})
	}
}

func TestHealthcheck(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		status  int
		wantErr bool
	}{
		{name: "ready", status: http.StatusOK},
		{name: "unavailable", status: http.StatusServiceUnavailable, wantErr: true},
		{name: "not found", status: http.StatusNotFound, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/readyz", r.URL.Path)
				w.WriteHeader(tt.status)
			}))
			t.Cleanup(server.Close)

			_, port, err := net.SplitHostPort(server.Listener.Addr().String())
			require.NoError(t, err)

			err = lifecycle.Healthcheck(context.Background(), port)
			assert.Equal(t, tt.wantErr, err != nil, err)
		})
	}
}
