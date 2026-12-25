// Package health serves the liveness and readiness probes.
//
//	health.NewHandler(logger, health.Check("database", pool.Ping)).Register(router)
//
// Liveness (/healthz, and /livez as an alias) never touches a dependency: a dependency that is
// down must not get the pod restarted. Readiness (/readyz) checks every dependency at once, so the
// pod stops taking traffic while one is unavailable.
package health

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/logging"
)

// Paths served by Register.
const (
	LivePath      = "/healthz"
	LiveAliasPath = "/livez"
	ReadyPath     = "/readyz"
)

// Answers in the "status" field. Argo Rollouts analyses and the helm-charts probes read them.
const (
	StatusOK          = "ok"
	StatusReady       = "ready"
	StatusUnavailable = "unavailable"
)

// DefaultTimeout bounds the readiness check.
const DefaultTimeout = 2 * time.Second

// Checker reports whether one dependency is available.
type Checker interface {
	Name() string
	Check(ctx context.Context) error
}

// Check adapts a function, such as pool.Ping, to a Checker named name.
func Check(name string, check func(ctx context.Context) error) Checker {
	return funcChecker{name: name, check: check}
}

type funcChecker struct {
	name  string
	check func(ctx context.Context) error
}

func (c funcChecker) Name() string                    { return c.name }
func (c funcChecker) Check(ctx context.Context) error { return c.check(ctx) }

// Response is the JSON body of the probes.
type Response struct {
	Status      string   `json:"status"`
	Unavailable []string `json:"unavailable,omitempty"`
}

// Handler serves the probes.
type Handler struct {
	checkers []Checker
	timeout  time.Duration
	logger   *slog.Logger
}

// NewHandler returns the probes.
//
// Parameters:
//   - logger: where the failed readiness checks are logged.
//   - checkers: the dependencies the readiness probe checks, within DefaultTimeout. None means
//     always ready.
func NewHandler(logger *slog.Logger, checkers ...Checker) *Handler {
	return &Handler{checkers: checkers, timeout: DefaultTimeout, logger: logger}
}

// WithTimeout changes how long the readiness check waits.
func (h *Handler) WithTimeout(timeout time.Duration) *Handler {
	h.timeout = timeout
	return h
}

// Register serves /healthz, /livez and /readyz on router.
func (h *Handler) Register(router gin.IRoutes) {
	router.GET(LivePath, h.Liveness)
	router.GET(LiveAliasPath, h.Liveness)
	router.GET(ReadyPath, h.Readiness)
}

// Liveness tells that the process is up: it answers 200 {"status":"ok"} and never checks a
// dependency.
func (h *Handler) Liveness(c *gin.Context) {
	c.JSON(http.StatusOK, Response{Status: StatusOK})
}

// Readiness tells whether the service can take traffic: 200 {"status":"ready"} when every
// dependency answers, and 503 {"status":"unavailable","unavailable":[names]} otherwise.
func (h *Handler) Readiness(c *gin.Context) {
	unavailable := h.Unavailable(c.Request.Context())
	if len(unavailable) > 0 {
		c.JSON(http.StatusServiceUnavailable, Response{Status: StatusUnavailable, Unavailable: unavailable})
		return
	}

	c.JSON(http.StatusOK, Response{Status: StatusReady})
}

// Unavailable checks every dependency at once and returns the names of those that failed.
//
// Each failure is logged as a warning, "Readiness check failed", with the attributes
// logging.DependencyFailure and logging.Err write: dependency.name, error.message and
// error.kind. One query finds both the failed probes and the failed calls of a dependency.
func (h *Handler) Unavailable(ctx context.Context) []string {
	ctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()

	errs := make([]error, len(h.checkers))

	var wg sync.WaitGroup
	for i, checker := range h.checkers {
		wg.Go(func() { errs[i] = checker.Check(ctx) })
	}

	wg.Wait()

	var unavailable []string

	for i, err := range errs {
		if err != nil {
			name := h.checkers[i].Name()
			h.logger.LogAttrs(ctx, slog.LevelWarn, "Readiness check failed",
				slog.Group(logging.DependencyKey, slog.String(logging.DependencyNameKey, name)),
				logging.Err(err),
			)
			unavailable = append(unavailable, name)
		}
	}

	return unavailable
}
