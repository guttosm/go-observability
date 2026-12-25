package middleware_test

import (
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/middleware"
)

// TestMain sets the mode of gin and the field names of its validator once, before any test
// runs: they are globals, and the tests run in parallel.
func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	middleware.UseJSONFieldNames()

	m.Run()
}
