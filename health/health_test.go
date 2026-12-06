package health_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/health"
	"github.com/guttosm/go-observability/health/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func init() { gin.SetMode(gin.TestMode) }

// dependency describes one mocked checker of a case.
type dependency struct {
	name string
	err  error
}

func newCheckers(t *testing.T, deps []dependency, expectCheck bool) []health.Checker {
	t.Helper()

	checkers := make([]health.Checker, 0, len(deps))

	for _, dep := range deps {
		checker := mocks.NewChecker(t)
		if expectCheck {
			checker.EXPECT().Check(mock.Anything).Return(dep.err).Once()

			if dep.err != nil {
				checker.EXPECT().Name().Return(dep.name).Once()
			}
		}

		checkers = append(checkers, checker)
	}

	return checkers
}

func TestProbes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		path            string
		deps            []dependency
		expectCheck     bool
		wantCode        int
		wantStatus      string
		wantUnavailable []string
	}{
		{name: "liveness never checks", path: health.LivePath, deps: []dependency{{name: "db", err: errors.New("down")}}, wantCode: http.StatusOK, wantStatus: health.StatusOK},
		{name: "livez alias", path: health.LiveAliasPath, deps: []dependency{{name: "db"}}, wantCode: http.StatusOK, wantStatus: health.StatusOK},
		{name: "ready without dependencies", path: health.ReadyPath, wantCode: http.StatusOK, wantStatus: health.StatusReady},
		{name: "ready when all answer", path: health.ReadyPath, deps: []dependency{{name: "db"}, {name: "broker"}}, expectCheck: true, wantCode: http.StatusOK, wantStatus: health.StatusReady},
		{
			name: "unavailable names the failing ones", path: health.ReadyPath, expectCheck: true,
			deps:     []dependency{{name: "db"}, {name: "broker", err: errors.New("down")}, {name: "cache", err: errors.New("timeout")}},
			wantCode: http.StatusServiceUnavailable, wantStatus: health.StatusUnavailable, wantUnavailable: []string{"broker", "cache"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			router := gin.New()
			health.New(newCheckers(t, tt.deps, tt.expectCheck)...).WithLogger(slog.New(slog.DiscardHandler)).Register(router)

			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, tt.path, nil))

			var body health.Response
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))

			assert.Equal(t, tt.wantCode, response.Code)
			assert.Equal(t, tt.wantStatus, body.Status)
			assert.Equal(t, tt.wantUnavailable, body.Unavailable)
		})
	}
}

func TestReadyChecksConcurrentlyWithinTimeout(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		slow    int
		timeout time.Duration
	}{
		{name: "one slow dependency", slow: 1, timeout: 50 * time.Millisecond},
		{name: "many slow dependencies run at once", slow: 8, timeout: 100 * time.Millisecond},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkers := make([]health.Checker, 0, tt.slow)

			var inFlight, peak atomic.Int64

			for range tt.slow {
				checker := mocks.NewChecker(t)
				checker.EXPECT().Check(mock.Anything).RunAndReturn(func(ctx context.Context) error {
					current := inFlight.Add(1)
					for {
						previous := peak.Load()
						if current <= previous || peak.CompareAndSwap(previous, current) {
							break
						}
					}

					<-ctx.Done()
					inFlight.Add(-1)

					return ctx.Err()
				}).Once()
				checker.EXPECT().Name().Return("slow").Once()
				checkers = append(checkers, checker)
			}

			unavailable := health.New(checkers...).WithTimeout(tt.timeout).WithLogger(slog.New(slog.DiscardHandler)).Unavailable(context.Background())

			assert.Len(t, unavailable, tt.slow)
			assert.Equal(t, int64(tt.slow), peak.Load(), "every check must run at the same time")
		})
	}
}

func TestCheckAdapter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
	}{
		{name: "nil error", err: nil},
		{name: "error passed through", err: errors.New("down")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checker := health.Check("db", func(context.Context) error { return tt.err })

			assert.Equal(t, "db", checker.Name())
			assert.Equal(t, tt.err, checker.Check(context.Background()))
		})
	}
}
