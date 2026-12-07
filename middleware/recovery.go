package middleware

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// Recovery recovers from panics, logs the panic and its stack under error.stack, records it on
// the span as an error, and answers 500.
//
// The panic value is only logged: it can hold internal details, so it is not sent to the client.
//
// Parameters:
//   - logger: where the panics are logged.
//   - opts: WithPanicResponse.
//
// Behavior:
//   - http.ErrAbortHandler is panicked again, as net/http expects.
func Recovery(logger *slog.Logger, opts ...Option) gin.HandlerFunc {
	o := newOptions(opts)

	return func(c *gin.Context) {
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}

			if recovered == http.ErrAbortHandler { //nolint:errorlint // the sentinel is re-panicked unchanged, as net/http expects
				panic(recovered)
			}

			logger.ErrorContext(c.Request.Context(), "Panic recovered",
				slog.Group("error",
					slog.String("message", fmt.Sprint(recovered)),
					slog.String("kind", "panic"),
					slog.String("stack", string(debug.Stack())),
				),
			)

			if span := trace.SpanFromContext(c.Request.Context()); span.IsRecording() {
				span.RecordError(fmt.Errorf("panic: %v", recovered), trace.WithStackTrace(true))
				span.SetStatus(codes.Error, "panic")
			}

			c.AbortWithStatusJSON(http.StatusInternalServerError, o.panicBody(c))
		}()

		c.Next()
	}
}
