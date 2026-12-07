package middleware

import (
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
)

// RequestLogger writes one record per request with the Datadog standard HTTP attributes:
// http.method, http.route, http.status_code, http.url_details.path, duration (nanoseconds) and
// network.client.ip. The level follows the status, see LevelFor.
//
// Parameters:
//   - logger: where the requests are logged. Log with a context, so records carry the trace ids.
//   - opts: WithSkipPaths.
func RequestLogger(logger *slog.Logger, opts ...Option) gin.HandlerFunc {
	o := newOptions(opts)

	return func(c *gin.Context) {
		start := time.Now()
		path := c.Request.URL.Path

		c.Next()

		if slices.Contains(o.skipPaths, path) {
			return
		}

		status := c.Writer.Status()

		attrs := []slog.Attr{
			slog.Group("http",
				slog.String("method", c.Request.Method),
				slog.String("route", c.FullPath()),
				slog.Int("status_code", status),
				slog.Group("url_details", slog.String("path", path)),
			),
			slog.Int64("duration", time.Since(start).Nanoseconds()),
			slog.Group("network", slog.Group("client", slog.String("ip", c.ClientIP()))),
		}

		if len(c.Errors) > 0 {
			attrs = append(attrs, slog.Group("error", slog.String("message", c.Errors.String())))
		}

		logger.LogAttrs(c.Request.Context(), LevelFor(status), "HTTP request", attrs...)
	}
}

// LevelFor is the log level of a request that answered status: error for 5xx, warn for 4xx,
// info otherwise.
func LevelFor(status int) slog.Level {
	switch {
	case status >= http.StatusInternalServerError:
		return slog.LevelError
	case status >= http.StatusBadRequest:
		return slog.LevelWarn
	default:
		return slog.LevelInfo
	}
}
