package main

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/config"
	"github.com/guttosm/go-observability/health"
	"github.com/guttosm/go-observability/metrics"
	"github.com/guttosm/go-observability/middleware"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// initializeApp sets up every dependency of the service.
//
// Parameters:
//   - cfg: the loaded configuration.
//   - logger: the logger of the service.
//
// Returns:
//   - *gin.Engine: the HTTP router.
//   - func(): releases what the service opened; call it after the server stopped.
//   - error: any initialization error. Whatever was opened is released in that case.
func initializeApp(cfg *config.Config, logger *slog.Logger) (*gin.Engine, func(), error) {
	meter := metrics.Meter("github.com/guttosm/go-observability/examples/basic")

	greetings, err := meter.Int64Counter("basic.greetings", metric.WithUnit("{greeting}"), metric.WithDescription("Greetings answered"))
	if err != nil {
		return nil, nil, err
	}

	gin.SetMode(gin.ReleaseMode)

	router := gin.New()
	router.Use(middleware.Observability(cfg.Service.Name, logger)...)
	health.NewHandler(logger).Register(router)

	router.GET("/hello/:lang", func(c *gin.Context) {
		lang := c.Param("lang")
		greetings.Add(c.Request.Context(), 1, metric.WithAttributes(attribute.String("lang", lang)))
		logger.InfoContext(c.Request.Context(), "greeting answered", "lang", lang)
		c.JSON(http.StatusOK, gin.H{"hello": lang})
	})

	return router, func() {}, nil
}
