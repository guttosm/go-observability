package middleware

import (
	"log/slog"

	"github.com/gin-gonic/gin"
)

// Observability returns every middleware of the package, in the order to register them:
// Tracing, TraceID, CorrelationID, RequestLogger, Recovery.
//
// Parameters:
//   - service: the service name of the server spans, such as cfg.Service.Name.
//   - logger: where the requests and the panics are logged.
//   - opts: changes to the defaults, passed to every middleware.
func Observability(service string, logger *slog.Logger, opts ...Option) []gin.HandlerFunc {
	return []gin.HandlerFunc{
		Tracing(service, opts...),
		TraceID(),
		CorrelationID(),
		RequestLogger(logger, opts...),
		Recovery(logger, opts...),
	}
}
