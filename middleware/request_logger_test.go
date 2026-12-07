package middleware_test

import (
	"log/slog"
	"net/http"
	"testing"

	"github.com/guttosm/go-observability/middleware"
	"github.com/stretchr/testify/assert"
)

func TestLevelFor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		status int
		want   slog.Level
	}{
		{status: http.StatusOK, want: slog.LevelInfo},
		{status: http.StatusFound, want: slog.LevelInfo},
		{status: http.StatusBadRequest, want: slog.LevelWarn},
		{status: http.StatusNotFound, want: slog.LevelWarn},
		{status: http.StatusInternalServerError, want: slog.LevelError},
		{status: http.StatusServiceUnavailable, want: slog.LevelError},
	}

	for _, tt := range tests {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, middleware.LevelFor(tt.status))
		})
	}
}
