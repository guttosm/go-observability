package httpclient_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/guttosm/go-observability/correlation"
	"github.com/guttosm/go-observability/instrumentation/httpclient"
	nethttp "github.com/guttosm/go-observability/internal/mocks/nethttp"
	"github.com/guttosm/go-observability/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

func TestClient(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		correlationID      string
		requestCorrelation string
		traced             bool
		baseErr            error
		status             int
		wantCorrelation    string
		wantTraceparent    bool
		wantSpanError      bool
	}{
		{name: "trace and correlation are sent", correlationID: "corr-5", traced: true, status: http.StatusNoContent, wantCorrelation: "corr-5", wantTraceparent: true},
		{name: "header set by the caller wins", correlationID: "corr-5", requestCorrelation: "explicit", traced: true, status: http.StatusOK, wantCorrelation: "explicit", wantTraceparent: true},
		{name: "no correlation without one in context", traced: true, status: http.StatusOK, wantTraceparent: true},
		{name: "server error marks the span", traced: true, status: http.StatusBadGateway, wantTraceparent: true, wantSpanError: true},
		{name: "transport error is returned and marks the span", traced: true, baseErr: errors.New("connection refused"), wantTraceparent: true, wantSpanError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			kit := testutil.NewOTel(t)

			var sent *http.Request

			base := nethttp.NewMockRoundTripper(t)
			base.EXPECT().RoundTrip(mock.Anything).RunAndReturn(func(r *http.Request) (*http.Response, error) {
				sent = r
				if tt.baseErr != nil {
					return nil, tt.baseErr
				}

				return &http.Response{StatusCode: tt.status, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}).Once()

			client := httpclient.New(
				httpclient.WithBase(base),
				httpclient.WithTimeout(time.Second),
				httpclient.WithTracerProvider(kit.Provider),
				httpclient.WithMeterProvider(sdkmetric.NewMeterProvider()),
				httpclient.WithPropagator(kit.Propagator),
			)

			ctx := context.Background()
			if tt.correlationID != "" {
				ctx = correlation.With(ctx, tt.correlationID)
			}

			ctx, parent := kit.Provider.Tracer("test").Start(ctx, "parent")
			defer parent.End()

			request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://keycloak.local/realms", nil)
			require.NoError(t, err)

			if tt.requestCorrelation != "" {
				request.Header.Set(correlation.Header, tt.requestCorrelation)
			}

			response, err := client.Do(request)
			if tt.baseErr != nil {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.NoError(t, response.Body.Close())
			}

			require.NotNil(t, sent)
			assert.Equal(t, tt.wantCorrelation, sent.Header.Get(correlation.Header))
			assert.Equal(t, tt.wantTraceparent, sent.Header.Get("traceparent") != "")
			assert.Empty(t, request.Header.Get("traceparent"), "the caller's request must not be changed")

			spans := kit.Recorder.Ended()
			require.Len(t, spans, 1)
			assert.Equal(t, tt.wantSpanError, spans[0].Status().Code == codes.Error)
		})
	}
}

func TestDefaults(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		opts        []httpclient.Option
		wantTimeout time.Duration
	}{
		{name: "default timeout", wantTimeout: httpclient.DefaultTimeout},
		{name: "zero means default", opts: []httpclient.Option{httpclient.WithTimeout(0)}, wantTimeout: httpclient.DefaultTimeout},
		{name: "explicit timeout", opts: []httpclient.Option{httpclient.WithTimeout(3 * time.Second)}, wantTimeout: 3 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			client := httpclient.New(tt.opts...)

			assert.Equal(t, tt.wantTimeout, client.Timeout)
			assert.NotNil(t, client.Transport)
			assert.NotNil(t, httpclient.Transport(tt.opts...))
		})
	}
}
