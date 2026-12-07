package middleware

import (
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/trace"
)

// TraceIDHeader is the response header that names the trace of a request.
const TraceIDHeader = "X-Trace-ID"

// TraceID answers traced requests with their trace id in X-Trace-ID, so a client reporting a
// problem can name the trace. Register it after Tracing.
func TraceID() gin.HandlerFunc {
	return func(c *gin.Context) {
		if span := trace.SpanContextFromContext(c.Request.Context()); span.HasTraceID() {
			c.Header(TraceIDHeader, span.TraceID().String())
		}

		c.Next()
	}
}
