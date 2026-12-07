package middleware_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/config"
	"github.com/guttosm/go-observability/correlation"
	"github.com/guttosm/go-observability/internal/testutil"
	"github.com/guttosm/go-observability/logging"
	"github.com/guttosm/go-observability/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

func TestObservability(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		path            string
		correlationID   string
		wantStatus      int
		wantSpan        string
		wantSpanError   bool
		wantLogLevel    string
		wantRoute       string
		wantCorrelation func(t *testing.T, got string)
		wantBody        string
	}{
		{
			name: "route is traced, logged and correlated", path: "/items/42", correlationID: "corr-9",
			wantStatus: http.StatusOK, wantSpan: "GET /items/:id", wantLogLevel: "INFO", wantRoute: "/items/:id",
			wantCorrelation: func(t *testing.T, got string) { t.Helper(); assert.Equal(t, "corr-9", got) },
		},
		{
			name: "missing correlation id is created", path: "/items/1",
			wantStatus: http.StatusOK, wantSpan: "GET /items/:id", wantLogLevel: "INFO", wantRoute: "/items/:id",
			wantCorrelation: func(t *testing.T, got string) { t.Helper(); assert.Len(t, got, 36) },
		},
		{
			name: "client error logs at warn", path: "/missing",
			wantStatus: http.StatusNotFound, wantSpan: "GET", wantLogLevel: "WARN", wantRoute: "",
			wantCorrelation: func(t *testing.T, got string) { t.Helper(); assert.NotEmpty(t, got) },
		},
		{
			name: "panic answers 500, logs the stack and fails the span", path: "/boom",
			wantStatus: http.StatusInternalServerError, wantSpan: "GET /boom", wantSpanError: true, wantLogLevel: "ERROR", wantRoute: "/boom",
			wantCorrelation: func(t *testing.T, got string) { t.Helper(); assert.NotEmpty(t, got) },
			wantBody:        "internal error",
		},
		{
			name: "probes are neither traced nor logged", path: "/healthz",
			wantStatus:      http.StatusOK,
			wantCorrelation: func(t *testing.T, got string) { t.Helper(); assert.NotEmpty(t, got) },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			kit := testutil.NewOTel(t)

			var logs bytes.Buffer

			logger := logging.New(&logs, &config.Config{Service: config.ServiceConfig{Name: "api"}}, logging.WithEnrichers(correlation.Enricher()))

			router := gin.New()
			router.Use(middleware.Observability("api", logger,
				middleware.WithTracerProvider(kit.Provider),
				middleware.WithMeterProvider(sdkmetric.NewMeterProvider()),
				middleware.WithPropagator(kit.Propagator),
			)...)
			router.GET("/items/:id", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
			router.GET("/boom", func(*gin.Context) { panic("kaboom") })
			router.GET("/healthz", func(c *gin.Context) { c.Status(http.StatusOK) })

			request := httptest.NewRequest(http.MethodGet, tt.path, nil)
			if tt.correlationID != "" {
				request.Header.Set(correlation.Header, tt.correlationID)
			}

			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			assert.Equal(t, tt.wantStatus, response.Code)
			tt.wantCorrelation(t, response.Header().Get(correlation.Header))

			if tt.wantBody != "" {
				assert.Contains(t, response.Body.String(), tt.wantBody)
			}

			spans := kit.Recorder.Ended()
			if tt.wantSpan == "" {
				assert.Empty(t, spans)
				assert.Empty(t, response.Header().Get(middleware.TraceIDHeader))
				assert.Zero(t, logs.Len(), logs.String())

				return
			}

			require.Len(t, spans, 1)
			assert.Equal(t, tt.wantSpan, spans[0].Name())
			assert.Equal(t, tt.wantSpanError, spans[0].Status().Code == codes.Error)
			assert.Equal(t, spans[0].SpanContext().TraceID().String(), response.Header().Get(middleware.TraceIDHeader))

			lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
			var record map[string]any
			require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &record))

			assert.Equal(t, tt.wantLogLevel, record["level"])
			assert.NotEmpty(t, record["dd.trace_id"])
			assert.Equal(t, response.Header().Get(correlation.Header), record[correlation.LogKey])

			httpAttrs, ok := record["http"].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, tt.wantRoute, httpAttrs["route"])
			assert.InDelta(t, float64(tt.wantStatus), httpAttrs["status_code"], 0)

			if tt.wantSpanError {
				assert.Contains(t, logs.String(), `"kind":"panic"`)
				assert.Contains(t, logs.String(), `"stack"`)
			}
		})
	}
}

func TestAbortHandlerIsRepanicked(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
	}{
		{name: "http.ErrAbortHandler reaches net/http"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			router := gin.New()
			router.Use(middleware.Observability("api", slog.New(slog.DiscardHandler), middleware.WithTracerProvider(testutil.NewOTel(t).Provider))...)
			router.GET("/abort", func(*gin.Context) { panic(http.ErrAbortHandler) })

			assert.PanicsWithValue(t, http.ErrAbortHandler, func() {
				router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/abort", nil))
			})
		})
	}
}
