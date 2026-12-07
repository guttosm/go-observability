package middleware

import (
	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/correlation"
)

// CorrelationID reuses the X-Correlation-ID of the request, or creates one, stores it in the
// request context for logs and messages, and echoes it in the response.
func CorrelationID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := correlation.Sanitize(c.GetHeader(correlation.Header))

		c.Request = c.Request.WithContext(correlation.With(c.Request.Context(), id))
		c.Header(correlation.Header, id)

		c.Next()
	}
}
