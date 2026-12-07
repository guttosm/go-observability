//go:build integration

package middleware_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/config"
	"github.com/guttosm/go-observability/correlation"
	"github.com/guttosm/go-observability/health"
	"github.com/guttosm/go-observability/instrumentation/httpclient"
	"github.com/guttosm/go-observability/internal/testutil"
	"github.com/guttosm/go-observability/logging"
	"github.com/guttosm/go-observability/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/trace"
)

// TestServiceToServiceOverRealHTTP runs two real servers: the client of the first calls the
// second, and the whole hop must be one trace with one correlation id.
func TestServiceToServiceOverRealHTTP(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		correlationID string
		downstream    int
		wantStatus    int
	}{
		{name: "successful hop", correlationID: "corr-hop", downstream: http.StatusOK, wantStatus: http.StatusOK},
		{name: "downstream failure is propagated", correlationID: "corr-fail", downstream: http.StatusServiceUnavailable, wantStatus: http.StatusBadGateway},
		{name: "correlation created at the edge", downstream: http.StatusOK, wantStatus: http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			kit := testutil.NewOTel(t)

			var logs bytes.Buffer

			logger := logging.New(&lockedBuffer{b: &logs}, &config.Config{Service: config.ServiceConfig{Name: "it"}}, logging.WithEnrichers(correlation.Enricher()))
			chain := func(service string) []gin.HandlerFunc {
				return middleware.Observability(service, logger, middleware.WithTracerProvider(kit.Provider),
					middleware.WithMeterProvider(sdkmetric.NewMeterProvider()), middleware.WithPropagator(kit.Propagator))
			}

			var downstreamCorrelation string

			var downstreamTrace trace.TraceID

			downstream := gin.New()
			downstream.Use(chain("downstream")...)
			health.NewHandler(logger).Register(downstream)
			downstream.GET("/work", func(c *gin.Context) {
				downstreamCorrelation = correlation.ID(c.Request.Context())
				downstreamTrace = trace.SpanContextFromContext(c.Request.Context()).TraceID()
				c.Status(tt.downstream)
			})

			downstreamServer := httptest.NewServer(downstream)
			t.Cleanup(downstreamServer.Close)

			client := httpclient.New(httpclient.WithTracerProvider(kit.Provider), httpclient.WithPropagator(kit.Propagator),
				httpclient.WithMeterProvider(sdkmetric.NewMeterProvider()))

			edge := gin.New()
			edge.Use(chain("edge")...)
			edge.GET("/call", func(c *gin.Context) {
				request, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, downstreamServer.URL+"/work", nil)
				if err != nil {
					c.Status(http.StatusInternalServerError)
					return
				}

				response, err := client.Do(request)
				if err != nil {
					c.Status(http.StatusBadGateway)
					return
				}

				_ = response.Body.Close()

				if response.StatusCode != http.StatusOK {
					c.Status(http.StatusBadGateway)
					return
				}

				c.Status(http.StatusOK)
			})

			edgeServer := httptest.NewServer(edge)
			t.Cleanup(edgeServer.Close)

			request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, edgeServer.URL+"/call", nil)
			require.NoError(t, err)

			if tt.correlationID != "" {
				request.Header.Set(correlation.Header, tt.correlationID)
			}

			response, err := http.DefaultClient.Do(request)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())

			assert.Equal(t, tt.wantStatus, response.StatusCode)

			edgeCorrelation := response.Header.Get(correlation.Header)
			if tt.correlationID != "" {
				assert.Equal(t, tt.correlationID, edgeCorrelation)
			}

			assert.Equal(t, edgeCorrelation, downstreamCorrelation, "correlation must cross the hop")
			assert.Equal(t, response.Header.Get(middleware.TraceIDHeader), downstreamTrace.String(), "trace must cross the hop")
			assert.Len(t, kit.Recorder.Ended(), 3, "edge server, client and downstream server spans")
		})
	}
}
