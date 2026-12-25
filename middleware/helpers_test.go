package middleware_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/guttosm/go-observability/config"
	"github.com/guttosm/go-observability/logging"
	"github.com/guttosm/go-observability/middleware"
	"github.com/stretchr/testify/require"
)

// marker is part of every value the tests send as if it were a secret or personal data: a log
// line or a field name holding it has leaked a value.
const marker = "MARKER"

// newLogger returns the logger of a service named api, as applications build it, writing to buf.
func newLogger(buf *bytes.Buffer) *slog.Logger {
	return logging.New(&lockedBuffer{b: buf}, &config.Config{Service: config.ServiceConfig{Name: "api"}})
}

// served is what one request left behind.
type served struct {
	response *httptest.ResponseRecorder
	// line is the request line as written; empty when the request was not logged.
	line string
	// record is line, decoded.
	record map[string]any
}

// group returns the object at path in the record ("http", "request"), or nil.
func (s served) group(path ...string) map[string]any {
	current := s.record

	for _, key := range path {
		current, _ = current[key].(map[string]any)
	}

	return current
}

// serve sends request through a router that has only RequestLogger and the routes of register.
func serve(t *testing.T, request *http.Request, register func(router *gin.Engine), opts ...middleware.Option) served {
	t.Helper()

	var logs bytes.Buffer

	router := gin.New()
	router.Use(middleware.RequestLogger(newLogger(&logs), opts...))
	register(router)

	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	result := served{response: response, line: strings.TrimSpace(logs.String())}
	if result.line != "" {
		require.NoError(t, json.Unmarshal([]byte(result.line), &result.record), result.line)
	}

	return result
}
