package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/correlation"
	"github.com/guttosm/go-observability/middleware"
	"github.com/stretchr/testify/assert"
)

func TestCorrelationID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		header  string
		wantNew bool // a new id replaces the one of the request
	}{
		{name: "the id of the request is kept", header: "corr-1"},
		{name: "a missing id is created", wantNew: true},
		{name: "an id longer than the maximum is replaced", header: strings.Repeat("x", correlation.MaxLength+1), wantNew: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var inContext string

			router := gin.New()
			router.Use(middleware.CorrelationID())
			router.GET("/", func(c *gin.Context) {
				inContext = correlation.ID(c.Request.Context())
				c.Status(http.StatusNoContent)
			})

			request := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.header != "" {
				request.Header.Set(correlation.Header, tt.header)
			}

			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			echoed := response.Header().Get(correlation.Header)
			assert.Equal(t, echoed, inContext, "the response echoes the id of the context")

			if tt.wantNew {
				assert.Len(t, echoed, 36, "a UUID")
				assert.NotEqual(t, tt.header, echoed)
				return
			}

			assert.Equal(t, tt.header, echoed)
		})
	}
}
