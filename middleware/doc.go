// Package middleware holds the observability middleware of Gin services: tracing and HTTP
// metrics, the trace id response header, the correlation id, one log record per request, and
// panic recovery.
//
// Observability returns them all, in the order to register them:
//
//	router := gin.New()
//	router.Use(middleware.Observability(cfg.Service.Name, logger)...)
//
// Each one can also be registered alone. By default they use the OpenTelemetry globals that
// telemetry.Setup installs; the With* options inject other providers.
package middleware
