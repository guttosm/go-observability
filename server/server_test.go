package server

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// waitFor returns what Run returned, and fails the test if it is still running.
func waitFor(t *testing.T, result <-chan error) error {
	t.Helper()

	select {
	case err := <-result:
		return err
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return")
		return nil
	}
}

func testConfig(addr string, shutdownTimeout time.Duration) Config {
	return Config{
		Addr:              addr,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		ShutdownTimeout:   shutdownTimeout,
	}
}

func TestRun(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		portInUse       bool          // another listener holds the port before Run starts
		inFlight        bool          // a slow request is running when the shutdown starts
		endsInTime      bool          // the slow request ends before the shutdown timeout
		shutdownTimeout time.Duration // how long Run waits for the requests in flight
		wantErr         string
	}{
		{
			name:            "serves until the context is cancelled, then stops gracefully",
			shutdownTimeout: 5 * time.Second,
		},
		{
			name:            "a request in flight ends before Run returns",
			inFlight:        true,
			endsInTime:      true,
			shutdownTimeout: 5 * time.Second,
		},
		{
			name:            "a request longer than the shutdown timeout is cut",
			inFlight:        true,
			shutdownTimeout: 100 * time.Millisecond,
			wantErr:         "server forced to shut down",
		},
		{
			name:            "a port already in use is reported",
			portInUse:       true,
			shutdownTimeout: time.Second,
			wantErr:         "listen on",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			received := make(chan struct{})
			release := make(chan struct{})
			t.Cleanup(func() {
				select {
				case <-release:
				default:
					close(release)
				}
			})

			mux := http.NewServeMux()
			mux.HandleFunc("/ready", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
			mux.HandleFunc("/slow", func(w http.ResponseWriter, _ *http.Request) {
				close(received)
				<-release
				w.WriteHeader(http.StatusNoContent)
			})

			var listener net.Listener
			var port string
			var err error
			if tt.portInUse {
				// Every interface, as the server listens, so the port is really taken.
				busy, err := net.Listen("tcp", ":0")
				require.NoError(t, err)
				t.Cleanup(func() { _ = busy.Close() })
				_, port, err = net.SplitHostPort(busy.Addr().String())
				require.NoError(t, err)
			} else {
				listener, err = net.Listen("tcp", "127.0.0.1:0")
				require.NoError(t, err)
				t.Cleanup(func() { _ = listener.Close() })
				_, port, err = net.SplitHostPort(listener.Addr().String())
				require.NoError(t, err)
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			result := make(chan error, 1)
			go func() {
				result <- run(ctx, mux, testConfig(":"+port, tt.shutdownTimeout), slog.New(slog.DiscardHandler), listener)
			}()

			if tt.portInUse {
				err = waitFor(t, result)
				require.Error(t, err)
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}

			base := "http://127.0.0.1:" + port
			client := &http.Client{Timeout: 10 * time.Second}
			require.Eventually(t, func() bool {
				resp, err := client.Get(base + "/ready")
				if err != nil {
					return false
				}
				_ = resp.Body.Close()
				return resp.StatusCode == http.StatusOK
			}, 10*time.Second, 20*time.Millisecond)

			status := make(chan int, 1)
			if tt.inFlight {
				go func() {
					resp, err := client.Get(base + "/slow")
					if err != nil {
						status <- 0
						return
					}
					_ = resp.Body.Close()
					status <- resp.StatusCode
				}()
				select {
				case <-received:
				case statusCode := <-status:
					t.Fatalf("slow request failed before reaching the handler (status %d)", statusCode)
				case <-time.After(10 * time.Second):
					t.Fatal("slow request did not reach the handler")
				}
			}

			cancel() // the shutdown signal

			if tt.inFlight && tt.endsInTime {
				select {
				case err := <-result:
					t.Fatalf("Run returned with a request in flight: %v", err)
				case <-time.After(200 * time.Millisecond):
				}
				close(release)
			}

			err = waitFor(t, result)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err, "a graceful shutdown is not an error")

			if tt.inFlight {
				assert.Equal(t, http.StatusNoContent, <-status, "the request in flight got its answer")
			}

			_, err = client.Get(base + "/ready")
			assert.Error(t, err, "the server refuses connections after the shutdown")
		})
	}
}

func TestRunCancelledBeforeServeClosesListener(t *testing.T) {
	t.Parallel()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()

	address := listener.Addr().String()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	result := make(chan error, 1)
	go func() {
		result <- run(ctx, http.NewServeMux(), testConfig(":0", time.Second), slog.New(slog.DiscardHandler), listener)
	}()

	require.NoError(t, waitFor(t, result))
	conn, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		t.Fatal("listener remained open after Run returned")
	}
}

func TestNewHTTPServer_SetsEveryTimeout(t *testing.T) {
	t.Parallel()

	cfg := testConfig(":8081", time.Second)
	srv := newHTTPServer(http.NewServeMux(), cfg)

	assert.Equal(t, ":8081", srv.Addr)
	assert.Equal(t, cfg.ReadHeaderTimeout, srv.ReadHeaderTimeout)
	assert.Equal(t, cfg.ReadTimeout, srv.ReadTimeout)
	assert.Equal(t, cfg.WriteTimeout, srv.WriteTimeout)
	assert.Equal(t, cfg.IdleTimeout, srv.IdleTimeout)
}
