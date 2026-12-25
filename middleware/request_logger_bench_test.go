package middleware_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/config"
	"github.com/guttosm/go-observability/logging"
	"github.com/guttosm/go-observability/middleware"
)

// discardResponse is a response writer that keeps nothing, so the benchmark measures the
// middleware and not httptest.
type discardResponse struct{ header http.Header }

func (d *discardResponse) Header() http.Header         { return d.header }
func (d *discardResponse) Write(p []byte) (int, error) { return len(p), nil }
func (d *discardResponse) WriteHeader(int)             {}

// benchmarkBody is a JSON object of about 1 KiB with twelve top-level fields, one of them nested.
func benchmarkBody() []byte {
	var b strings.Builder

	b.WriteString(`{"profile":{"first_name":"Ada","last_name":"Lovelace","tags":["a","b","c"]}`)

	for _, field := range []string{"email", "password", "document", "phone", "street", "city", "state", "country", "zip", "notes", "referrer"} {
		b.WriteString(`,"` + field + `":"` + strings.Repeat("x", 74) + `"`)
	}

	b.WriteString("}")

	return []byte(b.String())
}

// BenchmarkRequestLogger compares the request line with and without the shape of the request,
// for a JSON body of about 1 KiB that the handler reads to its end.
//
//	go test ./middleware -run '^$' -bench BenchmarkRequestLogger -benchmem
func BenchmarkRequestLogger(b *testing.B) {
	body := benchmarkBody()

	benchmarks := []struct {
		name string
		opts []middleware.Option
	}{
		{name: "shape_off"},
		{name: "shape_on", opts: []middleware.Option{middleware.WithRequestShape()}},
	}

	for _, bm := range benchmarks {
		b.Run(bm.name, func(b *testing.B) {
			logger := logging.New(io.Discard, &config.Config{Service: config.ServiceConfig{Name: "api"}})

			router := gin.New()
			router.Use(middleware.RequestLogger(logger, bm.opts...))
			router.POST("/signup", func(c *gin.Context) {
				_, _ = io.Copy(io.Discard, c.Request.Body)
				c.Status(http.StatusNoContent)
			})

			reader := bytes.NewReader(body)
			request := httptest.NewRequest(http.MethodPost, "/signup?source=web&campaign=launch", reader)
			request.Header.Set("Content-Type", "application/json")

			requestBody := request.Body
			response := &discardResponse{header: http.Header{}}

			b.SetBytes(int64(len(body)))
			b.ReportAllocs()

			for b.Loop() {
				reader.Reset(body)
				request.Body = requestBody

				router.ServeHTTP(response, request)
			}
		})
	}
}
