package middleware

import (
	"slices"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
)

// Tracing starts a server span per request, named after the route, and records
// http.server.request.duration, the RED metrics. It continues an incoming W3C trace.
//
// Parameters:
//   - service: the service name of the server spans.
//   - opts: WithSkipPaths, WithTracerProvider, WithMeterProvider, WithPropagator.
//
// Behavior:
//   - The span name and the metrics carry the route ("/users/:id"), never the path.
//   - The span carries the path as the client sent it in url.path, and the query in url.query,
//     where otelgin redacts the values of a few signature parameters only. WithPathSanitizer
//     does not change them: mask them where the spans are processed.
func Tracing(service string, opts ...Option) gin.HandlerFunc {
	o := newOptions(opts)

	otelOptions := []otelgin.Option{
		otelgin.WithGinFilter(func(c *gin.Context) bool {
			return !slices.Contains(o.skipPaths, c.Request.URL.Path)
		}),
	}

	if o.tracerProvider != nil {
		otelOptions = append(otelOptions, otelgin.WithTracerProvider(o.tracerProvider))
	}

	if o.meterProvider != nil {
		otelOptions = append(otelOptions, otelgin.WithMeterProvider(o.meterProvider))
	}

	if o.propagator != nil {
		otelOptions = append(otelOptions, otelgin.WithPropagators(o.propagator))
	}

	return otelgin.Middleware(service, otelOptions...)
}
