package middleware_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/internal/testutil"
	"github.com/guttosm/go-observability/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

// document is a number the tests send in a path as if it were personal data: a log line holding
// it has leaked it. No time, duration or address of a test line is eleven digits long.
const document = "52998224725"

func TestMaskDigits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		minRun int
		path   string
		want   string
	}{
		{name: "a path without digits is unchanged", minRun: 1, path: "/customers/me/orders", want: "/customers/me/orders"},
		{name: "an empty path is unchanged", minRun: 1, path: "", want: ""},
		{name: "a run of the minimum is masked", minRun: 6, path: "/orders/123456", want: "/orders/******"},
		{name: "a shorter run is kept", minRun: 6, path: "/orders/12345", want: "/orders/12345"},
		{name: "a longer run keeps its length", minRun: 6, path: "/customers/" + document, want: "/customers/***********"},
		{
			name: "every long run is masked, short ones stay", minRun: 6,
			path: "/v2/customers/" + document + "/orders/12/items/9876543",
			want: "/v2/customers/***********/orders/12/items/*******",
		},
		{name: "a run at the start", minRun: 3, path: "123/a", want: "***/a"},
		{name: "a run inside a segment", minRun: 3, path: "/files/report-20261225.pdf", want: "/files/report-********.pdf"},
		{name: "the whole path", minRun: 1, path: "0123456789", want: "**********"},
		{name: "a minimum of one masks every digit", minRun: 1, path: "/v2/a1b22", want: "/v*/a*b**"},
		{name: "zero is one", minRun: 0, path: "/v2/a1", want: "/v*/a*"},
		{name: "a negative minimum is one", minRun: -4, path: "/v2/a1", want: "/v*/a*"},
		{
			name: "a formatted document is several short runs", minRun: 3,
			path: "/customers/529.982.247-25", want: "/customers/***.***.***-25",
		},
		{name: "a formatted document with a minimum of one", minRun: 1, path: "/customers/529.982.247-25", want: "/customers/***.***.***-**"},
		{name: "digits of other scripts are not digits", minRun: 1, path: "/a/٣٤٥/１２", want: "/a/٣٤٥/１２"},
		{name: "the bytes around a run are kept", minRun: 2, path: "/é12ü/34", want: "/é**ü/**"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, middleware.MaskDigits(tt.minRun)(nil, tt.path))
		})
	}
}

// TestMaskDigitsAllocations holds the sanitizer to its cost: it runs on every request, and most
// paths hold nothing to mask.
//
//nolint:paralleltest // testing.AllocsPerRun cannot run in a parallel test
func TestMaskDigitsAllocations(t *testing.T) {
	tests := []struct {
		name string
		path string
		want float64
	}{
		{name: "nothing to mask", path: "/v2/customers/me/orders/12", want: 0},
		{name: "one run", path: "/v2/customers/" + document, want: 1},
		{name: "many runs", path: "/a/123456/b/1234567/c/12345678", want: 1},
	}

	mask := middleware.MaskDigits(6)

	for _, tt := range tests {
		//nolint:paralleltest // as the test: AllocsPerRun measures the whole process
		t.Run(tt.name, func(t *testing.T) {
			var masked string

			got := testing.AllocsPerRun(200, func() { masked = mask(nil, tt.path) })

			assert.InDelta(t, tt.want, got, 0, "allocations for %q, masked as %q", tt.path, masked)
		})
	}
}

func TestRequestLoggerPathSanitizer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		target    string
		opts      []middleware.Option
		wantCode  int
		wantLine  bool
		wantRoute string
		wantPath  string
		wantLeak  bool // the document is in the line
	}{
		{
			name: "without the option the path is logged as it was sent", target: "/customers/" + document,
			wantCode: http.StatusOK, wantLine: true, wantRoute: "/customers/:document", wantPath: "/customers/" + document, wantLeak: true,
		},
		{
			name: "a nil sanitizer is no sanitizer", target: "/customers/" + document,
			opts:     []middleware.Option{middleware.WithPathSanitizer(nil)},
			wantCode: http.StatusOK, wantLine: true, wantRoute: "/customers/:document", wantPath: "/customers/" + document, wantLeak: true,
		},
		{
			name: "the path of a matched route is masked", target: "/customers/" + document + "?verbose=1",
			opts:     []middleware.Option{middleware.WithPathSanitizer(middleware.MaskDigits(6))},
			wantCode: http.StatusOK, wantLine: true, wantRoute: "/customers/:document", wantPath: "/customers/***********",
		},
		{
			name: "the path of a request that matched no route is masked", target: "/custmers/" + document,
			opts:     []middleware.Option{middleware.WithPathSanitizer(middleware.MaskDigits(6))},
			wantCode: http.StatusNotFound, wantLine: true, wantPath: "/custmers/***********",
		},
		{
			name: "an escaped digit is masked with the others", target: "/customers/%35" + document[1:],
			opts:     []middleware.Option{middleware.WithPathSanitizer(middleware.MaskDigits(6))},
			wantCode: http.StatusOK, wantLine: true, wantRoute: "/customers/:document", wantPath: "/customers/***********",
		},
		{
			name: "a path with nothing to mask is unchanged", target: "/v2/ping",
			opts:     []middleware.Option{middleware.WithPathSanitizer(middleware.MaskDigits(6))},
			wantCode: http.StatusOK, wantLine: true, wantRoute: "/v2/ping", wantPath: "/v2/ping",
		},
		{
			name: "the sanitizer is given the context: the route in place of the path", target: "/customers/" + document,
			opts: []middleware.Option{middleware.WithPathSanitizer(func(c *gin.Context, path string) string {
				if route := c.FullPath(); route != "" {
					return route
				}

				return path
			})},
			wantCode: http.StatusOK, wantLine: true, wantRoute: "/customers/:document", wantPath: "/customers/:document",
		},
		{
			name: "skipped paths are compared as they were sent", target: "/healthz",
			opts: []middleware.Option{middleware.WithPathSanitizer(func(*gin.Context, string) string { return "/masked" })},
			// No route is registered for it: the request is skipped before the router answers.
			wantCode: http.StatusNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := serve(t, httptest.NewRequest(http.MethodGet, tt.target, nil), func(router *gin.Engine) {
				router.GET("/customers/:document", func(c *gin.Context) { c.Status(http.StatusOK) })
				router.GET("/v2/ping", func(c *gin.Context) { c.Status(http.StatusOK) })
			}, tt.opts...)

			assert.Equal(t, tt.wantCode, got.response.Code)
			require.Equal(t, tt.wantLine, got.line != "", got.line)

			if !tt.wantLine {
				return
			}

			assert.Equal(t, tt.wantRoute, got.group("http")["route"])
			assert.Equal(t, tt.wantPath, got.group("http", "url_details")["path"])
			assert.Equal(t, tt.wantLeak, strings.Contains(got.line, document), got.line)
		})
	}
}

// TestPathSanitizerLeavesTheSpan holds the documentation to the facts: the sanitizer changes the
// request line, and the server span keeps the path as it was sent.
func TestPathSanitizerLeavesTheSpan(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		target       string
		wantLogPath  string
		wantSpanName string
		wantSpanPath string
	}{
		{
			name: "a matched route", target: "/customers/" + document,
			wantLogPath: "/customers/***********", wantSpanName: "GET /customers/:document", wantSpanPath: "/customers/" + document,
		},
		{
			name: "no route", target: "/custmers/" + document,
			wantLogPath: "/custmers/***********", wantSpanName: "GET", wantSpanPath: "/custmers/" + document,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var logs bytes.Buffer

			kit := testutil.NewOTel(t)

			router := gin.New()
			router.Use(middleware.Observability("api", newLogger(&logs),
				middleware.WithTracerProvider(kit.Provider),
				middleware.WithMeterProvider(sdkmetric.NewMeterProvider()),
				middleware.WithPropagator(kit.Propagator),
				middleware.WithPathSanitizer(middleware.MaskDigits(6)),
			)...)
			router.GET("/customers/:document", func(c *gin.Context) { c.Status(http.StatusOK) })

			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, tt.target, nil))

			var line struct {
				HTTP struct {
					URL struct {
						Path string `json:"path"`
					} `json:"url_details"`
				} `json:"http"`
			}

			require.NoError(t, json.Unmarshal(logs.Bytes(), &line), logs.String())
			assert.Equal(t, tt.wantLogPath, line.HTTP.URL.Path)
			assert.NotContains(t, logs.String(), document)

			spans := kit.Recorder.Ended()
			require.Len(t, spans, 1)
			assert.Equal(t, tt.wantSpanName, spans[0].Name())

			var spanPath string

			for _, attribute := range spans[0].Attributes() {
				if attribute.Key == "url.path" {
					spanPath = attribute.Value.AsString()
				}
			}

			assert.Equal(t, tt.wantSpanPath, spanPath)
		})
	}
}

// FuzzMaskDigits checks what MaskDigits promises of any path: the same length, the same bytes
// outside the runs it masks, and no run of the minimum left.
func FuzzMaskDigits(f *testing.F) {
	for _, seed := range []string{"", "/", "/customers/52998224725", "/v2/a/12/b/123456", "529.982.247-25", "/é12ü/34", "0", "**12**"} {
		f.Add(seed, 6)
		f.Add(seed, 1)
	}

	f.Fuzz(func(t *testing.T, path string, minRun int) {
		got := middleware.MaskDigits(minRun)(nil, path)

		require.Len(t, got, len(path))

		minRun = max(minRun, 1)
		run := 0

		for i := range len(path) {
			digit := path[i] >= '0' && path[i] <= '9'

			switch {
			case !digit:
				run = 0

				require.Equal(t, path[i], got[i], "byte %d of %q became %q", i, path, got)
			case got[i] == '*':
				run = 0
			default:
				run++

				require.Equal(t, path[i], got[i], "byte %d of %q became %q", i, path, got)
				require.Less(t, run, minRun, "%q keeps a run of %d digits in %q", got, run, path)
			}
		}
	})
}

// BenchmarkMaskDigits measures the sanitizer on a path with nothing to mask and on one with a
// document.
//
//	go test ./middleware -run '^$' -bench BenchmarkMaskDigits -benchmem
func BenchmarkMaskDigits(b *testing.B) {
	mask := middleware.MaskDigits(6)

	for _, bench := range []struct{ name, path string }{
		{name: "nothing_to_mask", path: "/v2/customers/me/orders/12"},
		{name: "one_run", path: "/v2/customers/" + document + "/orders/12"},
	} {
		b.Run(bench.name, func(b *testing.B) {
			b.ReportAllocs()

			for b.Loop() {
				_ = mask(nil, bench.path)
			}
		})
	}
}
