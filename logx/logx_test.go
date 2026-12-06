package logx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"testing"

	"github.com/guttosm/go-observability/logx"
	"github.com/guttosm/go-observability/logx/mocks"
	"github.com/guttosm/go-observability/servicemeta"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
)

func decode(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()

	if buf.Len() == 0 {
		return nil
	}

	var record map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &record), buf.String())

	return record
}

func tracedContext(t *testing.T) context.Context {
	t.Helper()

	traceID, err := trace.TraceIDFromHex("0102030405060708090a0b0c0d0e0f10")
	require.NoError(t, err)

	spanID, err := trace.SpanIDFromHex("1112131415161718")
	require.NoError(t, err)

	return trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID}))
}

func TestNew(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		info    servicemeta.Info
		opts    []logx.Option
		log     func(ctx context.Context, logger *slog.Logger)
		ctx     func(t *testing.T) context.Context
		want    map[string]any
		absent  []string
		written bool
	}{
		{
			name:    "unified service tags",
			info:    servicemeta.Info{Name: "api", Env: "production", Version: "sha-1a2b3c4"},
			log:     func(ctx context.Context, l *slog.Logger) { l.InfoContext(ctx, "hello") },
			want:    map[string]any{"service": "api", "env": "production", "version": "sha-1a2b3c4", "msg": "hello", "level": "INFO"},
			written: true,
		},
		{
			name:    "blank env and version are left out",
			info:    servicemeta.Info{Name: "api"},
			log:     func(ctx context.Context, l *slog.Logger) { l.InfoContext(ctx, "hello") },
			want:    map[string]any{"service": "api"},
			absent:  []string{"env", "version", "trace_id"},
			written: true,
		},
		{
			name: "trace ids in OpenTelemetry and Datadog forms",
			info: servicemeta.Info{Name: "api"},
			ctx:  tracedContext,
			log:  func(ctx context.Context, l *slog.Logger) { l.InfoContext(ctx, "traced") },
			want: map[string]any{
				"trace_id": "0102030405060708090a0b0c0d0e0f10", "span_id": "1112131415161718",
				"dd.trace_id": "651345242494996240", "dd.span_id": "1230066625199609624",
			},
			written: true,
		},
		{
			name:    "records below the level are dropped",
			info:    servicemeta.Info{Name: "api"},
			opts:    []logx.Option{logx.WithLevel(slog.LevelWarn)},
			log:     func(ctx context.Context, l *slog.Logger) { l.InfoContext(ctx, "dropped") },
			written: false,
		},
		{
			name: "derived loggers keep attributes",
			info: servicemeta.Info{Name: "api"},
			log: func(ctx context.Context, l *slog.Logger) {
				l.With("component", "relay").WithGroup("g").InfoContext(ctx, "x", "k", "v")
			},
			want:    map[string]any{"component": "relay", "g": map[string]any{"k": "v"}},
			written: true,
		},
		{
			name: "error attribute and bare errors",
			info: servicemeta.Info{Name: "api"},
			log: func(ctx context.Context, l *slog.Logger) {
				l.ErrorContext(ctx, "failed", logx.Err(fs.ErrNotExist), "cause", errors.New("raw"))
			},
			want:    map[string]any{"error": map[string]any{"message": "file does not exist", "kind": "*errors.errorString"}, "cause": "raw"},
			written: true,
		},
		{
			name:    "nil error adds nothing",
			info:    servicemeta.Info{Name: "api"},
			log:     func(ctx context.Context, l *slog.Logger) { l.InfoContext(ctx, "ok", logx.Err(nil)) },
			absent:  []string{"error"},
			written: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			if tt.ctx != nil {
				ctx = tt.ctx(t)
			}

			var buf bytes.Buffer

			tt.log(ctx, logx.New(&buf, tt.info, tt.opts...))

			record := decode(t, &buf)
			assert.Equal(t, tt.written, record != nil)

			for key, want := range tt.want {
				assert.Equal(t, want, record[key], key)
			}

			for _, key := range tt.absent {
				assert.NotContains(t, record, key)
			}
		})
	}
}

func TestEnrichers(t *testing.T) {
	t.Parallel()

	type key struct{}

	tests := []struct {
		name   string
		value  string
		expect func(m *mocks.Enricher)
		want   map[string]any
	}{
		{
			name:  "fields of every enricher are added",
			value: "s-1",
			expect: func(m *mocks.Enricher) {
				m.EXPECT().Enrich(mock.Anything).Return([]slog.Attr{slog.String("tenant", "acme")}).Once()
			},
			want: map[string]any{"tenant": "acme", "saga_id": "s-1"},
		},
		{
			name:  "enrichers returning nothing add nothing",
			value: "",
			expect: func(m *mocks.Enricher) {
				m.EXPECT().Enrich(mock.Anything).Return(nil).Once()
			},
			want: map[string]any{"service": "api"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			enricher := mocks.NewEnricher(t)
			tt.expect(enricher)

			saga := logx.ContextValue("saga_id", func(ctx context.Context) string { s, _ := ctx.Value(key{}).(string); return s })

			var buf bytes.Buffer

			logx.New(&buf, servicemeta.Info{Name: "api"}, logx.WithEnrichers(enricher, saga)).
				InfoContext(context.WithValue(context.Background(), key{}, tt.value), "step")

			record := decode(t, &buf)
			for k, want := range tt.want {
				assert.Equal(t, want, record[k], k)
			}

			if tt.value == "" {
				assert.NotContains(t, record, "saga_id")
			}
		})
	}
}

func TestParseLevel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    slog.Level
		wantErr error
	}{
		{name: "empty is info", input: "", want: slog.LevelInfo},
		{name: "case insensitive", input: "DEBUG", want: slog.LevelDebug},
		{name: "warning alias", input: "warning", want: slog.LevelWarn},
		{name: "trimmed", input: " error ", want: slog.LevelError},
		{name: "unknown", input: "loud", want: slog.LevelInfo, wantErr: logx.ErrInvalidLevel},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := logx.ParseLevel(tt.input)

			assert.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestConcurrentLoggingIsSafe(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	logger := logx.New(&lockedWriter{w: &buf}, servicemeta.Info{Name: "api"})

	tests := make([]struct{ name string }, 16)
	for i := range tests {
		tests[i].name = string(rune('a' + i))
	}

	t.Run("group", func(t *testing.T) {
		t.Parallel()

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				for range 50 {
					logger.With("worker", tt.name).InfoContext(tracedContext(t), "tick")
				}
			})
		}
	})
}
