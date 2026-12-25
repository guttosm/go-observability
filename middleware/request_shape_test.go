package middleware_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readBody is a handler that reads the whole body, as binding does, and answers "ok".
func readBody(c *gin.Context) {
	_, _ = io.Copy(io.Discard, c.Request.Body)
	c.String(http.StatusOK, "ok")
}

// manyKeys returns a JSON object with count keys named k000, k001, ... holding marker values.
func manyKeys(count int) string {
	var b strings.Builder

	b.WriteString("{")

	for i := range count {
		if i > 0 {
			b.WriteString(",")
		}

		fmt.Fprintf(&b, `"k%03d":"%s"`, i, marker)
	}

	b.WriteString("}")

	return b.String()
}

// names returns k000 ... up to count, as the decoded log line holds them.
func names(count int) []any {
	list := make([]any, count)
	for i := range list {
		list[i] = fmt.Sprintf("k%03d", i)
	}

	return list
}

func TestRequestShape(t *testing.T) {
	t.Parallel()

	// huge is far over the bytes looked at: its last key is never seen.
	huge := `{"first":"` + strings.Repeat(marker, 200_000) + `","last":1}`

	tests := []struct {
		name        string
		method      string
		target      string
		contentType string
		body        string
		chunked     bool // the request has no Content-Length
		nilBody     bool // the request has a nil Body
		handler     gin.HandlerFunc
		opts        []middleware.Option
		// wantBytes is http.request.body_bytes when it is not the length of body.
		wantBytes int
		// wantRequest is the rest of the http.request group, and wantResponse the whole
		// http.response group; nil means the line has no such group.
		wantRequest  map[string]any
		wantResponse map[string]any
	}{
		{
			name:        "only the names of the top level of a JSON body",
			contentType: "application/json",
			body: `{"user":{"email":"` + marker + `@x","profile":{"cpf":"` + marker + `"}},"password":"` + marker +
				`","items":[{"sku":"` + marker + `"},["` + marker + `"]],"amount":10,"active":true,"note":null}`,
			wantRequest: map[string]any{
				"content_type": "application/json", "fields": []any{"active", "amount", "items", "note", "password", "user"},
			},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "the parameters and the case of the content type are dropped",
			contentType:  "Application/JSON; charset=utf-8; boundary=" + marker,
			body:         `{"a":1}`,
			wantRequest:  map[string]any{"content_type": "application/json", "fields": []any{"a"}},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "a +json media type is JSON",
			contentType:  "application/merge-patch+json",
			body:         " \n\t{\"nickname\":\"" + marker + "\"}",
			wantRequest:  map[string]any{"content_type": "application/merge-patch+json", "fields": []any{"nickname"}},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "an array at the top level has no fields",
			contentType:  "application/json",
			body:         `[{"email":"` + marker + `"},{"email":"` + marker + `"}]`,
			wantRequest:  map[string]any{"content_type": "application/json"},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "a string at the top level has no fields",
			contentType:  "application/json",
			body:         `"` + marker + `"`,
			wantRequest:  map[string]any{"content_type": "application/json"},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "malformed JSON gives the keys seen so far",
			contentType:  "application/json",
			body:         `{"a":1,"b":{"c":` + marker + `,"d":]]]},"e":}}}}"f":1`,
			wantRequest:  map[string]any{"content_type": "application/json", "fields": []any{"a", "b"}},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "JSON cut in the middle of a key leaves that key out",
			contentType:  "application/json",
			body:         `{"email":"` + marker + `","passw`,
			wantRequest:  map[string]any{"content_type": "application/json", "fields": []any{"email"}},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "JSON cut in the middle of a value keeps the keys before it",
			contentType:  "application/json",
			body:         `{"email":"x","password":"` + marker,
			wantRequest:  map[string]any{"content_type": "application/json", "fields": []any{"email", "password"}},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "values that look like JSON are not read as keys",
			contentType:  "application/json",
			body:         `{"b":"},{\"` + marker + `\":1,","a":"\\","b":2,"c":"x\\\"","d":{"}":[{"]":"{"}]}}`,
			wantRequest:  map[string]any{"content_type": "application/json", "fields": []any{"a", "b", "c", "d"}},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:        "names are sanitized, never trusted",
			contentType: "application/json",
			body:        `{"first name":1,"naïve":2,"a\"b":3,"line\nbreak":4,"ok_1.x-y":5,"":6,"日本":7}`,
			wantRequest: map[string]any{
				"content_type": "application/json",
				"fields":       []any{"??", "a??b", "first?name", "line?nbreak", "na?ve", "ok_1.x-y"},
			},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "a huge body is looked at up to the limit",
			contentType:  "application/json",
			body:         huge,
			wantRequest:  map[string]any{"content_type": "application/json", "fields": []any{"first"}, "fields_truncated": true},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "the bytes looked at can be changed",
			contentType:  "application/json",
			body:         `{"a":1,"b":2,"c":3,"d":4}`,
			opts:         []middleware.Option{middleware.WithRequestShapeLimits(middleware.RequestShapeLimits{MaxBytes: 12})},
			wantRequest:  map[string]any{"content_type": "application/json", "fields": []any{"a", "b"}, "fields_truncated": true},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:        "the names stop at the cap",
			contentType: "application/json",
			body:        manyKeys(40),
			wantRequest: map[string]any{
				"content_type": "application/json", "fields": names(middleware.DefaultShapeMaxNames), "fields_truncated": true,
			},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "exactly as many names as the cap is not truncated",
			contentType:  "application/json",
			body:         manyKeys(3) + "   ",
			opts:         []middleware.Option{middleware.WithRequestShapeLimits(middleware.RequestShapeLimits{MaxNames: 3})},
			wantRequest:  map[string]any{"content_type": "application/json", "fields": names(3)},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "a long name is cut",
			contentType:  "application/json",
			body:         `{"` + strings.Repeat("n", 100) + `":1,"abcdefghij":2}`,
			opts:         []middleware.Option{middleware.WithRequestShapeLimits(middleware.RequestShapeLimits{MaxNameLength: 4})},
			wantRequest:  map[string]any{"content_type": "application/json", "fields": []any{"abcd", "nnnn"}},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:        "the keys of a form body",
			contentType: "application/x-www-form-urlencoded",
			body:        "email=" + marker + "%40x&password=" + marker + "&remember&filter%5Bname%5D=" + marker + "&email=again&=novalue",
			handler: func(c *gin.Context) {
				_ = c.PostForm("email")
				c.String(http.StatusOK, "ok")
			},
			wantRequest: map[string]any{
				"content_type": "application/x-www-form-urlencoded",
				"fields":       []any{"email", "filter?name?", "password", "remember"},
			},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "a body nobody read has no fields, and the size the client declared",
			contentType:  "application/json",
			body:         `{"email":"` + marker + `"}`,
			handler:      func(c *gin.Context) { c.String(http.StatusOK, "ok") },
			wantRequest:  map[string]any{"content_type": "application/json"},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:        "a body read in part counts what was read",
			contentType: "application/json",
			body:        `{"email":"` + marker + `","password":"` + marker + `"}`,
			handler: func(c *gin.Context) {
				_, _ = io.ReadFull(c.Request.Body, make([]byte, 20))
				c.String(http.StatusOK, "ok")
			},
			wantBytes:    20,
			wantRequest:  map[string]any{"content_type": "application/json", "fields": []any{"email"}},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "a body without a declared size counts what was read",
			contentType:  "application/json",
			body:         `{"email":"` + marker + `"}`,
			chunked:      true,
			wantRequest:  map[string]any{"content_type": "application/json", "fields": []any{"email"}},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "a body of another type has its size and no fields",
			contentType:  "text/plain",
			body:         `{"email":"` + marker + `"}`,
			wantRequest:  map[string]any{"content_type": "text/plain"},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:         "a huge body of another type is counted and not copied",
			contentType:  "multipart/form-data; boundary=x",
			body:         huge,
			wantRequest:  map[string]any{"content_type": "multipart/form-data"},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:        "a handler that limits the body still reads through the recorder",
			contentType: "application/json",
			body:        `{"email":"` + marker + `"}`,
			handler: func(c *gin.Context) {
				c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
				readBody(c)
			},
			wantRequest:  map[string]any{"content_type": "application/json", "fields": []any{"email"}},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:        "a handler that replaces the body with another one is left alone",
			contentType: "application/json",
			body:        `{"email":"` + marker + `"}`,
			handler: func(c *gin.Context) {
				c.Request.Body = io.NopCloser(strings.NewReader(`{"other":1}`))
				readBody(c)
			},
			wantRequest:  map[string]any{"content_type": "application/json"},
			wantResponse: map[string]any{"body_bytes": 2.0},
		},
		{
			name:        "the names of the query parameters, never their values",
			method:      http.MethodGet,
			target:      "/things?page=2&token=" + marker + "&sort=asc&page=3&q%20x=" + marker + "&flag&=" + marker + "&a+b=1",
			handler:     func(c *gin.Context) { c.Status(http.StatusNoContent) },
			wantRequest: map[string]any{"query_keys": []any{"a?b", "flag", "page", "q?x", "sort", "token"}},
		},
		{
			name:        "the query keys stop at the cap",
			method:      http.MethodGet,
			target:      "/things?c=1&b=2&a=3&d=4",
			handler:     func(c *gin.Context) { c.Status(http.StatusNoContent) },
			opts:        []middleware.Option{middleware.WithRequestShapeLimits(middleware.RequestShapeLimits{MaxNames: 2})},
			wantRequest: map[string]any{"query_keys": []any{"b", "c"}, "query_keys_truncated": true},
		},
		{
			name:         "a request without a body and without a query has no request group",
			method:       http.MethodGet,
			handler:      func(c *gin.Context) { c.String(http.StatusOK, "hello") },
			wantResponse: map[string]any{"body_bytes": 5.0},
		},
		{
			name:        "a request with a nil body is served",
			contentType: "application/json",
			nilBody:     true,
			handler:     func(c *gin.Context) { c.Status(http.StatusNoContent) },
			wantRequest: map[string]any{"content_type": "application/json"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			method := tt.method
			if method == "" {
				method = http.MethodPost
			}

			target := tt.target
			if target == "" {
				target = "/things"
			}

			var body io.Reader
			if tt.body != "" {
				body = strings.NewReader(tt.body)
			}

			if tt.chunked {
				body = io.MultiReader(body) // not a type httptest knows the length of
			}

			request := httptest.NewRequest(method, target, body)
			if tt.contentType != "" {
				request.Header.Set("Content-Type", tt.contentType)
			}

			if tt.nilBody {
				request.Body = nil
			}

			handler := tt.handler
			if handler == nil {
				handler = readBody
			}

			opts := tt.opts
			if opts == nil {
				opts = []middleware.Option{middleware.WithRequestShape()}
			}

			wantRequest := tt.wantRequest
			if tt.body != "" {
				wantRequest["body_bytes"] = float64(len(tt.body))
				if tt.wantBytes > 0 {
					wantRequest["body_bytes"] = float64(tt.wantBytes)
				}
			}

			got := serve(t, request, func(router *gin.Engine) { router.Handle(method, "/things", handler) }, opts...)

			require.NotEmpty(t, got.line)
			assert.NotContains(t, got.line, marker)

			httpGroup := got.group("http")

			if wantRequest == nil {
				assert.NotContains(t, httpGroup, "request")
			} else {
				assert.Equal(t, wantRequest, httpGroup["request"])
			}

			if tt.wantResponse == nil {
				assert.NotContains(t, httpGroup, "response")
			} else {
				assert.Equal(t, tt.wantResponse, httpGroup["response"])
			}

			// The standard attributes are still there, next to the shape.
			assert.Equal(t, method, httpGroup["method"])
			assert.Equal(t, "/things", httpGroup["route"])
			assert.Equal(t, 1, strings.Count(got.line, `"http":`))
		})
	}
}

func TestRequestShapeIsOptIn(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		target   string
		opts     []middleware.Option
		wantLine bool
		wantHTTP []string // the members of the http group
	}{
		{
			name: "without the option the request line is what it was", target: "/things?a=1", wantLine: true,
			wantHTTP: []string{"method", "route", "status_code", "url_details"},
		},
		{
			name: "with the option it gains the request and the response", target: "/things?a=1", wantLine: true,
			opts:     []middleware.Option{middleware.WithRequestShape()},
			wantHTTP: []string{"method", "route", "status_code", "url_details", "request", "response"},
		},
		{
			name: "a skipped path is neither logged nor inspected", target: "/healthz",
			opts: []middleware.Option{middleware.WithRequestShape()},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var (
				original io.ReadCloser
				seen     io.ReadCloser
			)

			request := httptest.NewRequest(http.MethodPost, tt.target, strings.NewReader(`{"email":"`+marker+`"}`))
			request.Header.Set("Content-Type", "application/json")
			original = request.Body

			handler := func(c *gin.Context) {
				seen = c.Request.Body
				readBody(c)
			}

			got := serve(t, request, func(router *gin.Engine) {
				router.POST("/things", handler)
				router.POST("/healthz", handler)
			}, tt.opts...)

			assert.Equal(t, tt.wantLine, got.line != "")
			assert.Equal(t, original, request.Body, "the body of the request is the original again")

			if !tt.wantLine {
				assert.Equal(t, original, seen, "the body of a skipped path is not wrapped")
				return
			}

			members := make([]string, 0, len(got.group("http")))
			for member := range got.group("http") {
				members = append(members, member)
			}

			assert.ElementsMatch(t, tt.wantHTTP, members)
		})
	}
}

// TestRequestShapeOfConcurrentRequests shares one middleware, and so one pool of buffers,
// between requests in flight together: each line must describe its own request.
func TestRequestShapeOfConcurrentRequests(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	router := gin.New()
	router.Use(middleware.RequestLogger(newLogger(&logs), middleware.WithRequestShape()))
	router.POST("/things/:id", readBody)

	const clients, requestsEach = 32, 20

	// The goroutines are the clients; they are awaited before the lines are read.
	var clientsDone sync.WaitGroup

	for client := range clients {
		clientsDone.Go(func() {
			id := strconv.Itoa(client)

			for range requestsEach {
				body := `{"field_` + id + `":"` + strings.Repeat(marker, 300) + `","common":1}`

				request := httptest.NewRequest(http.MethodPost, "/things/"+id, strings.NewReader(body))
				request.Header.Set("Content-Type", "application/json")

				response := httptest.NewRecorder()
				router.ServeHTTP(response, request)

				assert.Equal(t, http.StatusOK, response.Code)
			}
		})
	}

	clientsDone.Wait()

	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	require.Len(t, lines, clients*requestsEach)

	for _, line := range lines {
		assert.NotContains(t, line, marker)

		// The id of the request is the last segment of its path: its fields must be its own.
		_, id, _ := strings.Cut(line, `"path":"/things/`)
		id, _, _ = strings.Cut(id, `"`)

		assert.Contains(t, line, `"fields":["common","field_`+id+`"]`)
	}
}
