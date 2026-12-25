package middleware

import (
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/logging"
)

// RequestLogger writes one record per request, with the message "HTTP request" and the Datadog
// standard HTTP attributes. The level follows the status, see LevelFor.
//
// Every request:
//   - http.method, http.route, http.status_code
//   - http.url_details.path: the path as the client sent it, or what WithPathSanitizer made of
//     it.
//   - duration (nanoseconds)
//   - network.client.ip
//   - the attributes added with AddLogAttrs
//
// A request with an outcome (SetOutcome or Fail):
//   - error.code: the code the client received.
//   - error.kind: the Kind of the outcome, or KindFromStatus of the response status.
//   - error.message: the rejected fields ("email: required; password: min=8"), else the reason,
//     else the code. It is built from the outcome only, never from an error.
//   - error.fields: the rejected fields as "field:rule", when there are any.
//   - error.cause: the message of the last c.Errors entry, for a status of 500 and above only.
//     The errors of the context are not written for a lower status: they may quote the request.
//
// A request without an outcome:
//   - error.message: c.Errors.String(), when the handlers recorded errors.
//   - error.kind: KindFromStatus, for a status of 400 and above.
//
// With WithRequestShape:
//   - http.request.content_type: the media type, without its parameters.
//   - http.request.body_bytes: the bytes of the body the handlers read, or the Content-Length
//     when they read nothing.
//   - http.request.fields: the names of the top-level keys of a JSON object body, or the keys
//     of a form body, sorted and without duplicates. They are taken from what the handlers
//     read: a body nobody read has no fields.
//   - http.request.fields_truncated: true when the body is longer than the bytes looked at, or
//     has more names than the cap.
//   - http.request.query_keys: the names of the query parameters, sorted and without
//     duplicates; http.request.query_keys_truncated: true when there are more than the cap.
//   - http.response.body_bytes: the bytes of the response body.
//
// Names are never values: every character of a name outside [A-Za-z0-9_.-] is written "?".
//
// Parameters:
//   - logger: where the requests are logged. Log with a context, so records carry the trace ids.
//   - opts: WithSkipPaths, WithPathSanitizer, WithRequestShape, WithRequestShapeLimits.
func RequestLogger(logger *slog.Logger, opts ...Option) gin.HandlerFunc {
	o := newOptions(opts)

	var shape *shapeInspector
	if o.shape {
		shape = newShapeInspector(o.shapeLimits)
	}

	return func(c *gin.Context) {
		start := time.Now()
		path := c.Request.URL.Path

		if slices.Contains(o.skipPaths, path) {
			c.Next()
			return
		}

		var watch requestWatch
		if shape != nil {
			watch = shape.watch(c.Request)
		}

		c.Next()

		status := c.Writer.Status()

		if o.sanitizePath != nil {
			path = o.sanitizePath(c, path)
		}

		httpAttrs := make([]slog.Attr, 0, 6)
		httpAttrs = append(httpAttrs,
			slog.String("method", c.Request.Method),
			slog.String("route", c.FullPath()),
			slog.Int("status_code", status),
			slog.Group("url_details", slog.String("path", path)),
		)

		if shape != nil {
			httpAttrs = shape.appendShape(httpAttrs, c, watch)
		}

		extra := logAttrsOf(c)

		attrs := make([]slog.Attr, 0, 4+len(extra))
		attrs = append(attrs,
			slog.Attr{Key: "http", Value: slog.GroupValue(httpAttrs...)},
			slog.Int64(logging.DurationKey, time.Since(start).Nanoseconds()),
			slog.Group("network", slog.Group("client", slog.String("ip", c.ClientIP()))),
		)

		if failure := errorAttrs(c, status); len(failure) > 0 {
			attrs = append(attrs, slog.Attr{Key: logging.ErrorKey, Value: slog.GroupValue(failure...)})
		}

		if len(extra) > 0 {
			attrs = logging.MergeGroups(append(attrs, extra...))
		}

		logger.LogAttrs(c.Request.Context(), LevelFor(status), "HTTP request", attrs...)
	}
}

// errorAttrs returns the members of the error group of the request line, see RequestLogger.
func errorAttrs(c *gin.Context, status int) []slog.Attr {
	outcome, recorded := OutcomeOf(c)
	if !recorded {
		var attrs []slog.Attr

		if len(c.Errors) > 0 {
			attrs = append(attrs, slog.String(logging.ErrorMessageKey, c.Errors.String()))
		}

		if kind := KindFromStatus(status); kind != "" {
			attrs = append(attrs, slog.String(logging.ErrorKindKey, string(kind)))
		}

		return attrs
	}

	attrs := make([]slog.Attr, 0, 5)

	if outcome.Code != "" {
		attrs = append(attrs, slog.String("code", outcome.Code))
	}

	kind := outcome.Kind
	if kind == "" {
		kind = KindFromStatus(status)
	}

	if kind != "" {
		attrs = append(attrs, slog.String(logging.ErrorKindKey, string(kind)))
	}

	if message := outcome.summary(); message != "" {
		attrs = append(attrs, slog.String(logging.ErrorMessageKey, message))
	}

	if len(outcome.Fields) > 0 {
		fields := make([]string, len(outcome.Fields))
		for i, field := range outcome.Fields {
			fields[i] = field.String()
		}

		attrs = append(attrs, slog.Any("fields", fields))
	}

	if status >= http.StatusInternalServerError && len(c.Errors) > 0 {
		attrs = append(attrs, slog.String("cause", c.Errors.Last().Error()))
	}

	return attrs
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
