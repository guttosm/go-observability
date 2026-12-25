package middleware_test

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/internal/testutil"
	"github.com/guttosm/go-observability/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

func TestKindFromStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		status int
		want   middleware.Kind
	}{
		{status: http.StatusOK, want: ""},
		{status: http.StatusFound, want: ""},
		{status: http.StatusBadRequest, want: middleware.KindValidation},
		{status: http.StatusUnprocessableEntity, want: middleware.KindValidation},
		{status: http.StatusUnauthorized, want: middleware.KindAuthentication},
		{status: http.StatusForbidden, want: middleware.KindAuthorization},
		{status: http.StatusNotFound, want: middleware.KindNotFound},
		{status: http.StatusConflict, want: middleware.KindConflict},
		{status: http.StatusTooManyRequests, want: middleware.KindRateLimited},
		{status: http.StatusRequestEntityTooLarge, want: middleware.KindValidation},
		{status: http.StatusMethodNotAllowed, want: middleware.KindValidation},
		{status: http.StatusBadGateway, want: middleware.KindDependency},
		{status: http.StatusServiceUnavailable, want: middleware.KindDependency},
		{status: http.StatusGatewayTimeout, want: middleware.KindDependency},
		{status: http.StatusInternalServerError, want: middleware.KindInternal},
		{status: http.StatusNotImplemented, want: middleware.KindInternal},
	}

	for _, tt := range tests {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, middleware.KindFromStatus(tt.status))
		})
	}
}

func TestRequestLoggerOutcome(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		handler   gin.HandlerFunc
		wantLevel string
		// wantError is the whole error group of the request line; nil means it has none.
		wantError map[string]any
	}{
		{
			name: "rejected fields are the message of a validation failure",
			handler: func(c *gin.Context) {
				middleware.SetOutcome(c, middleware.Outcome{Code: "invalid_request", Fields: []middleware.FieldError{
					{Field: "email", Rule: "required"}, {Field: "password", Rule: "min=8"},
				}})
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
			},
			wantLevel: "WARN",
			wantError: map[string]any{
				"code": "invalid_request", "kind": "validation", "message": "email: required; password: min=8",
				"fields": []any{"email:required", "password:min=8"},
			},
		},
		{
			name: "the reason explains a 401",
			handler: func(c *gin.Context) {
				middleware.SetOutcome(c, middleware.Outcome{Code: "invalid_credentials", Reason: "account_locked"})
				c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid_credentials"})
			},
			wantLevel: "WARN",
			wantError: map[string]any{"code": "invalid_credentials", "kind": "authentication", "message": "account_locked"},
		},
		{
			name: "the code is the message when there is nothing else",
			handler: func(c *gin.Context) {
				middleware.SetOutcome(c, middleware.Outcome{Code: "email_taken"})
				c.JSON(http.StatusConflict, gin.H{"error": "email_taken"})
			},
			wantLevel: "WARN",
			wantError: map[string]any{"code": "email_taken", "kind": "conflict", "message": "email_taken"},
		},
		{
			name: "the kind of the outcome wins over the status",
			handler: func(c *gin.Context) {
				middleware.SetOutcome(c, middleware.Outcome{Code: "ledger_unavailable", Kind: middleware.KindDependency})
				c.JSON(http.StatusInternalServerError, gin.H{"error": "ledger_unavailable"})
			},
			wantLevel: "ERROR",
			wantError: map[string]any{"code": "ledger_unavailable", "kind": "dependency", "message": "ledger_unavailable"},
		},
		{
			name: "a later outcome replaces the first",
			handler: func(c *gin.Context) {
				middleware.SetOutcome(c, middleware.Outcome{Code: "first"})
				middleware.SetOutcome(c, middleware.Outcome{Code: "forbidden", Reason: "missing_scope"})
				c.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
			},
			wantLevel: "WARN",
			wantError: map[string]any{"code": "forbidden", "kind": "authorization", "message": "missing_scope"},
		},
		{
			name: "the errors of the context are not written for a client error with an outcome",
			handler: func(c *gin.Context) {
				_ = c.Error(errors.New(`strconv.Atoi: parsing "` + marker + `-4411": invalid syntax`))
				middleware.SetOutcome(c, middleware.Outcome{Code: "invalid_id"})
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_id"})
			},
			wantLevel: "WARN",
			wantError: map[string]any{"code": "invalid_id", "kind": "validation", "message": "invalid_id"},
		},
		{
			name: "a server error with an outcome also has its cause",
			handler: func(c *gin.Context) {
				_ = c.Error(errors.New("first failure"))
				middleware.Fail(c, http.StatusInternalServerError, middleware.Outcome{Code: "internal_error"}, errors.New("insert user: pool exhausted"))
				c.JSON(http.StatusInternalServerError, gin.H{"error": "internal_error"})
			},
			wantLevel: "ERROR",
			wantError: map[string]any{
				"code": "internal_error", "kind": "internal", "message": "internal_error", "cause": "insert user: pool exhausted",
			},
		},
		{
			name: "a server error without a recorded error has no cause",
			handler: func(c *gin.Context) {
				middleware.Fail(c, http.StatusBadGateway, middleware.Outcome{Code: "ledger_unavailable", Reason: "circuit_open"}, nil)
				c.JSON(http.StatusBadGateway, gin.H{"error": "ledger_unavailable"})
			},
			wantLevel: "ERROR",
			wantError: map[string]any{"code": "ledger_unavailable", "kind": "dependency", "message": "circuit_open"},
		},
		{
			name: "without an outcome the errors of the context are the message, as before",
			handler: func(c *gin.Context) {
				_ = c.Error(errors.New("boom"))
				c.Status(http.StatusBadRequest)
			},
			wantLevel: "WARN",
			wantError: map[string]any{"message": "Error #01: boom\n", "kind": "validation"},
		},
		{
			name:      "without an outcome a failed status still has its kind",
			handler:   func(c *gin.Context) { c.Status(http.StatusTooManyRequests) },
			wantLevel: "WARN",
			wantError: map[string]any{"kind": "rate_limited"},
		},
		{
			name:      "a success has no error",
			handler:   func(c *gin.Context) { c.Status(http.StatusNoContent) },
			wantLevel: "INFO",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := serve(t, httptest.NewRequest(http.MethodPost, "/things", nil), func(router *gin.Engine) {
				router.POST("/things", tt.handler)
			})

			assert.Equal(t, "HTTP request", got.record["msg"])
			assert.Equal(t, tt.wantLevel, got.record["level"])
			assert.NotContains(t, got.line, marker)

			if tt.wantError == nil {
				assert.NotContains(t, got.record, "error")
				return
			}

			assert.Equal(t, tt.wantError, got.record["error"])

			// The attributes every request line had before are still there.
			assert.Equal(t, "POST", got.group("http")["method"])
			assert.Equal(t, "/things", got.group("http")["route"])
			assert.Equal(t, "/things", got.group("http", "url_details")["path"])
			assert.Contains(t, got.record, "duration")
			assert.Contains(t, got.group("network", "client"), "ip")
		})
	}
}

func TestOutcomeOf(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		record    func(c *gin.Context)
		want      middleware.Outcome
		wantFound bool
	}{
		{name: "nothing recorded", record: func(*gin.Context) {}},
		{
			name:      "the outcome of SetOutcome is returned as it was set",
			record:    func(c *gin.Context) { middleware.SetOutcome(c, middleware.Outcome{Code: "not_found"}) },
			want:      middleware.Outcome{Code: "not_found"},
			wantFound: true,
		},
		{
			name: "Fail fills the kind from the status",
			record: func(c *gin.Context) {
				middleware.Fail(c, http.StatusForbidden, middleware.Outcome{Code: "forbidden"}, nil)
			},
			want:      middleware.Outcome{Code: "forbidden", Kind: middleware.KindAuthorization},
			wantFound: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			tt.record(c)

			got, found := middleware.OutcomeOf(c)

			assert.Equal(t, tt.wantFound, found)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestFail proves the contract on spans: otelgin marks the server span as failed whenever
// c.Errors is not empty, so a client error must reach the log through the outcome only.
func TestFail(t *testing.T) {
	t.Parallel()

	type signup struct {
		Email string `json:"email" binding:"required,email"`
	}

	bindError := func(c *gin.Context) error {
		var body signup
		return c.ShouldBindJSON(&body)
	}

	tests := []struct {
		name          string
		body          string
		handler       gin.HandlerFunc
		wantStatus    int
		wantSpanError bool
		wantErrors    int // entries of c.Errors
		wantOutcome   middleware.Outcome
	}{
		{
			name: "a 400 with Fail leaves the span unset",
			body: `{"email":"` + marker + `"}`,
			handler: func(c *gin.Context) {
				middleware.Fail(c, http.StatusBadRequest, middleware.Outcome{Code: "invalid_request"}, bindError(c))
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
			},
			wantStatus: http.StatusBadRequest,
			wantOutcome: middleware.Outcome{
				Code: "invalid_request", Kind: middleware.KindValidation,
				Fields: []middleware.FieldError{{Field: "email", Rule: "email"}},
			},
		},
		{
			name: "a 401 with Fail leaves the span unset",
			handler: func(c *gin.Context) {
				middleware.Fail(c, http.StatusUnauthorized, middleware.Outcome{Code: "invalid_credentials", Reason: "unknown_user"}, errors.New("no such user"))
				c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid_credentials"})
			},
			wantStatus:  http.StatusUnauthorized,
			wantOutcome: middleware.Outcome{Code: "invalid_credentials", Kind: middleware.KindAuthentication, Reason: "unknown_user"},
		},
		{
			name: "the fields given to Fail are kept",
			body: `{}`,
			handler: func(c *gin.Context) {
				fields := []middleware.FieldError{{Field: "email", Rule: "disposable_domain"}}
				middleware.Fail(c, http.StatusUnprocessableEntity, middleware.Outcome{Code: "invalid_request", Fields: fields}, bindError(c))
				c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_request"})
			},
			wantStatus: http.StatusUnprocessableEntity,
			wantOutcome: middleware.Outcome{
				Code: "invalid_request", Kind: middleware.KindValidation,
				Fields: []middleware.FieldError{{Field: "email", Rule: "disposable_domain"}},
			},
		},
		{
			name: "a 500 with Fail fails the span and records the error",
			handler: func(c *gin.Context) {
				middleware.Fail(c, http.StatusInternalServerError, middleware.Outcome{Code: "internal_error"}, errors.New("pool exhausted"))
				c.JSON(http.StatusInternalServerError, gin.H{"error": "internal_error"})
			},
			wantStatus:    http.StatusInternalServerError,
			wantSpanError: true,
			wantErrors:    1,
			wantOutcome:   middleware.Outcome{Code: "internal_error", Kind: middleware.KindInternal},
		},
		{
			name: "a dependency that closed the connection is not a malformed body",
			handler: func(c *gin.Context) {
				middleware.Fail(c, http.StatusBadGateway, middleware.Outcome{Code: "ledger_unavailable"}, io.ErrUnexpectedEOF)
				c.JSON(http.StatusBadGateway, gin.H{"error": "ledger_unavailable"})
			},
			wantStatus:    http.StatusBadGateway,
			wantSpanError: true,
			wantErrors:    1,
			wantOutcome:   middleware.Outcome{Code: "ledger_unavailable", Kind: middleware.KindDependency},
		},
		{
			name: "c.Error on a 400 fails the span: why client errors go through Fail",
			handler: func(c *gin.Context) {
				_ = c.Error(errors.New("bad input"))
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
			},
			wantStatus:    http.StatusBadRequest,
			wantSpanError: true,
			wantErrors:    1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			kit := testutil.NewOTel(t)

			var (
				outcome    middleware.Outcome
				errorCount int
				nextRan    bool
			)

			router := gin.New()
			router.Use(middleware.Observability("api", slog.New(slog.DiscardHandler),
				middleware.WithTracerProvider(kit.Provider),
				middleware.WithMeterProvider(sdkmetric.NewMeterProvider()),
				middleware.WithPropagator(kit.Propagator),
			)...)
			router.Use(func(c *gin.Context) {
				c.Next()

				outcome, _ = middleware.OutcomeOf(c)
				errorCount = len(c.Errors)
			})
			router.POST("/signup", tt.handler, func(*gin.Context) { nextRan = true })

			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/signup", strings.NewReader(tt.body)))

			assert.Equal(t, tt.wantStatus, response.Code)
			assert.Equal(t, tt.wantOutcome, outcome)
			assert.Equal(t, tt.wantErrors, errorCount)
			assert.Equal(t, tt.wantOutcome.Code == "", nextRan, "Fail aborts the handlers that follow")

			spans := kit.Recorder.Ended()
			require.Len(t, spans, 1)

			if tt.wantSpanError {
				assert.Equal(t, codes.Error, spans[0].Status().Code)
			} else {
				assert.Equal(t, codes.Unset, spans[0].Status().Code)
			}
		})
	}
}

func TestAddLogAttrs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		handler gin.HandlerFunc
		want    map[string]any // keys of the record and their values
		once    []string       // keys the line must hold exactly once
	}{
		{
			name: "attributes are added to the request line",
			handler: func(c *gin.Context) {
				middleware.AddLogAttrs(c, slog.Group("usr", slog.String("id", "u-1")), slog.String("tenant", "acme"))
			},
			want: map[string]any{"usr": map[string]any{"id": "u-1"}, "tenant": "acme"},
		},
		{
			name: "groups of several calls are merged",
			handler: func(c *gin.Context) {
				middleware.AddLogAttrs(c, slog.Group("usr", slog.String("id", "u-1")))
				middleware.AddLogAttrs(c)
				middleware.AddLogAttrs(c, slog.Group("usr", slog.String("role", "admin")), slog.Group("client", slog.String("id", "c-9")))
			},
			want: map[string]any{"usr": map[string]any{"id": "u-1", "role": "admin"}, "client": map[string]any{"id": "c-9"}},
			once: []string{"usr"},
		},
		{
			name: "a group of the request line gains members without losing its own",
			handler: func(c *gin.Context) {
				middleware.AddLogAttrs(c, slog.Group("network", slog.Group("client", slog.String("asn", "AS64500"))))
			},
			want: map[string]any{"network": map[string]any{"client": map[string]any{"ip": "192.0.2.1", "asn": "AS64500"}}},
			once: []string{"network", "client"},
		},
		{
			name:    "nothing added changes nothing",
			handler: func(*gin.Context) {},
			want:    map[string]any{"service": "api"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := serve(t, httptest.NewRequest(http.MethodGet, "/me", nil), func(router *gin.Engine) {
				router.GET("/me", tt.handler)
			})

			for key, want := range tt.want {
				assert.Equal(t, want, got.record[key], key)
			}

			for _, key := range tt.once {
				assert.Equal(t, 1, strings.Count(got.line, `"`+key+`":`), "%s in %s", key, got.line)
			}
		})
	}
}
