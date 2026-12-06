//go:build integration

package ginx_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/correlation"
	"github.com/guttosm/go-observability/ginx"
	"github.com/guttosm/go-observability/health"
	"github.com/guttosm/go-observability/httpclient"
	"github.com/guttosm/go-observability/internal/testotel"
	"github.com/guttosm/go-observability/logx"
	"github.com/guttosm/go-observability/servicemeta"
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

			kit := testotel.New(t)

			var logs bytes.Buffer

			logger := logx.New(&lockedBuffer{b: &logs}, servicemeta.Info{Name: "it"}, logx.WithEnrichers(correlation.Enricher()))
			middleware := func(service string) []gin.HandlerFunc {
				return ginx.Middleware(service, ginx.WithLogger(logger), ginx.WithTracerProvider(kit.Provider),
					ginx.WithMeterProvider(sdkmetric.NewMeterProvider()), ginx.WithPropagator(kit.Propagator))
			}

			var downstreamCorrelation string

			var downstreamTrace trace.TraceID

			downstream := gin.New()
			downstream.Use(middleware("downstream")...)
			health.New().WithLogger(logger).Register(downstream)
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
			edge.Use(middleware("edge")...)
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
			assert.Equal(t, response.Header.Get(ginx.TraceIDHeader), downstreamTrace.String(), "trace must cross the hop")
			assert.Len(t, kit.Recorder.Ended(), 3, "edge server, client and downstream server spans")
		})
	}
}
