package main

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/config"
	"github.com/guttosm/go-observability/health"
	"github.com/guttosm/go-observability/logging"
	"github.com/guttosm/go-observability/metrics"
	"github.com/guttosm/go-observability/middleware"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// greetingRequest is the body of POST /greetings.
type greetingRequest struct {
	Lang string `json:"lang" binding:"required,oneof=en pt es"`
	Name string `json:"name" binding:"required,max=64"`
}

// greetings are the greetings the service knows. Spanish is accepted by the contract and not
// written yet, which is what the 503 of the example stands for.
var greetings = map[string]string{"en": "hello", "pt": "olá"}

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

	answered, err := meter.Int64Counter("basic.greetings", metric.WithUnit("{greeting}"), metric.WithDescription("Greetings answered"))
	if err != nil {
		return nil, nil, err
	}

	gin.SetMode(gin.ReleaseMode)

	// Validation errors name the fields as the client sends them: "lang", not "Lang".
	middleware.UseJSONFieldNames()

	router := gin.New()
	// WithRequestShape adds the names of what each request carried to its line, never a value.
	router.Use(middleware.Observability(cfg.Service.Name, logger, middleware.WithRequestShape())...)
	health.NewHandler(logger).Register(router)

	router.GET("/hello/:lang", func(c *gin.Context) {
		lang := c.Param("lang")
		answered.Add(c.Request.Context(), 1, metric.WithAttributes(attribute.String("lang", lang)))
		logger.InfoContext(c.Request.Context(), "greeting answered", "lang", lang)
		c.JSON(http.StatusOK, gin.H{"hello": lang})
	})

	router.POST("/greetings", func(c *gin.Context) {
		ctx := c.Request.Context()

		// A client error: Fail records the code and the rejected fields ("name: required") on
		// the request line and leaves the span alone. The body of the response is the
		// application's own.
		var request greetingRequest
		if err := c.ShouldBindJSON(&request); err != nil {
			middleware.Fail(c, http.StatusBadRequest, middleware.Outcome{Code: "invalid_request"}, err)
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})

			return
		}

		// Once validated, lang is one of three values: safe as a log attribute and a metric label.
		middleware.AddLogAttrs(c, slog.String("lang", request.Lang))

		greeting, known := greetings[request.Lang]
		if !known {
			// A failure of the service: the decision says why, and Fail also calls c.Error for a
			// status of 500 and above, which marks the span as failed.
			logging.Decision(ctx, logger, "greeting", logging.OutcomeFailure, "language_not_translated")
			middleware.Fail(c, http.StatusServiceUnavailable,
				middleware.Outcome{Code: "greeting_unavailable", Reason: "language_not_translated"}, errNotTranslated)
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "greeting_unavailable"})

			return
		}

		answered.Add(ctx, 1, metric.WithAttributes(attribute.String("lang", request.Lang)))
		logging.Decision(ctx, logger, "greeting", logging.OutcomeSuccess, "")
		c.JSON(http.StatusCreated, gin.H{"greeting": greeting})
	})

	return router, func() {}, nil
}
