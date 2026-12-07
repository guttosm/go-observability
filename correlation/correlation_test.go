package correlation_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/guttosm/go-observability/config"
	"github.com/guttosm/go-observability/correlation"
	"github.com/guttosm/go-observability/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSanitize(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		keep     bool
		wantSize int
	}{
		{name: "usable id is kept", input: "abc", keep: true, wantSize: 3},
		{name: "longest accepted id is kept", input: strings.Repeat("x", correlation.MaxLength), keep: true, wantSize: correlation.MaxLength},
		{name: "empty gets a uuid", input: "", wantSize: 36},
		{name: "too long gets a uuid", input: strings.Repeat("x", correlation.MaxLength+1), wantSize: 36},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := correlation.Sanitize(tt.input)

			assert.Len(t, got, tt.wantSize)
			assert.Equal(t, tt.keep, got == tt.input)
		})
	}
}

func TestContextAndEnricher(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		ctx  context.Context
		want string
	}{
		{name: "no id", ctx: context.Background(), want: ""},
		{name: "id carried", ctx: correlation.With(context.Background(), "corr-1"), want: "corr-1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, correlation.ID(tt.ctx))

			var buf bytes.Buffer

			logging.New(&buf, &config.Config{Service: config.ServiceConfig{Name: "api"}}, logging.WithEnrichers(correlation.Enricher())).InfoContext(tt.ctx, "x")

			var record map[string]any
			require.NoError(t, json.Unmarshal(buf.Bytes(), &record))

			if tt.want == "" {
				assert.NotContains(t, record, correlation.LogKey)
			} else {
				assert.Equal(t, tt.want, record[correlation.LogKey])
			}
		})
	}
}
