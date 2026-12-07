package server

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHealthcheck(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		status  int // 0 means nothing listens on the port
		wantErr string
	}{
		{name: "ready", status: http.StatusOK},
		{name: "unavailable", status: http.StatusServiceUnavailable, wantErr: "503 Service Unavailable"},
		{name: "not found", status: http.StatusNotFound, wantErr: "404 Not Found"},
		{name: "nothing listens", wantErr: "healthcheck:"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var port string
			if tt.status == 0 {
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				require.NoError(t, err)
				_, port, err = net.SplitHostPort(listener.Addr().String())
				require.NoError(t, err)
				require.NoError(t, listener.Close())
			} else {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "/readyz", r.URL.Path)
					w.WriteHeader(tt.status)
				}))
				t.Cleanup(srv.Close)

				var err error
				_, port, err = net.SplitHostPort(srv.Listener.Addr().String())
				require.NoError(t, err)
			}

			err := Healthcheck(t.Context(), port)

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}
