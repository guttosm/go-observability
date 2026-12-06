// Command basic is the smallest service wired with go-observability: JSON logs with the unified
// service tags, traces and RED metrics over OTLP, correlation ids, probes and graceful shutdown.
//
//	DD_SERVICE=basic DD_ENV=local OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4317 go run ./examples/basic
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/correlation"
	"github.com/guttosm/go-observability/ginx"
	"github.com/guttosm/go-observability/health"
	"github.com/guttosm/go-observability/lifecycle"
	"github.com/guttosm/go-observability/logx"
	"github.com/guttosm/go-observability/metricx"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

func main() {
	os.Exit(lifecycle.Main("basic", start,
		lifecycle.WithLogOptions(logx.WithEnrichers(correlation.Enricher())),
	))
}

func start(_ context.Context, rt lifecycle.Runtime) (*lifecycle.App, error) {
	meter := metricx.Meter("github.com/guttosm/go-observability/examples/basic")

	greetings, err := meter.Int64Counter("basic.greetings", metric.WithUnit("{greeting}"), metric.WithDescription("Greetings answered"))
	if err != nil {
		return nil, err
	}

	gin.SetMode(gin.ReleaseMode)

	router := gin.New()
	router.Use(ginx.Middleware(rt.Info.Name)...)
	health.New().Register(router)

	router.GET("/hello/:lang", func(c *gin.Context) {
		lang := c.Param("lang")
		greetings.Add(c.Request.Context(), 1, metric.WithAttributes(attribute.String("lang", lang)))
		slog.InfoContext(c.Request.Context(), "Greeting answered", "lang", lang)
		c.JSON(http.StatusOK, gin.H{"hello": lang})
	})

	return &lifecycle.App{Handler: router}, nil
}
