package postgres_test

import (
	"context"
	"errors"
	"testing"

	"github.com/guttosm/go-observability/instrumentation/postgres"
	"github.com/guttosm/go-observability/internal/testutil"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/otel/codes"
)

func TestOperation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		sql  string
		want string
	}{
		{name: "lowercase keyword", sql: "select 1", want: "SELECT"},
		{name: "comments and blank lines skipped", sql: "-- comment\n\n  insert into t values (1)", want: "INSERT"},
		{name: "empty", sql: "", want: "QUERY"},
		{name: "only comments", sql: "\n-- only a comment\n", want: "QUERY"},
		{name: "cte", sql: "WITH x AS (SELECT 1) SELECT * FROM x", want: "WITH"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, postgres.Operation(tt.sql))
		})
	}
}

func TestTracer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		inTrace       bool
		rootSpans     bool
		sql           string
		err           error
		wantSpan      string
		wantSpanError bool
	}{
		{name: "outside a trace no span", sql: "select 1"},
		{name: "outside a trace with root spans", rootSpans: true, sql: "select 1", wantSpan: "postgresql SELECT"},
		{name: "inside a trace", inTrace: true, sql: "update t set a = 1", wantSpan: "postgresql UPDATE"},
		{name: "failed statement", inTrace: true, sql: "insert into t values (1)", err: errors.New("deadlock"), wantSpan: "postgresql INSERT", wantSpanError: true},
		{name: "no rows is not a failure", inTrace: true, sql: "select a from t", err: pgx.ErrNoRows, wantSpan: "postgresql SELECT"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			kit := testutil.NewOTel(t)

			opts := []postgres.Option{postgres.WithTracerProvider(kit.Provider)}
			if tt.rootSpans {
				opts = append(opts, postgres.WithRootSpans())
			}

			tracer := postgres.New("ledger", opts...)

			ctx := context.Background()
			if tt.inTrace {
				parent, parentSpan := kit.Provider.Tracer("t").Start(ctx, "request")
				defer parentSpan.End()

				ctx = parent
			}

			ctx = tracer.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: tt.sql})
			tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: tt.err})

			spans := kit.Recorder.Ended()
			if tt.wantSpan == "" {
				assert.Empty(t, spans)
				return
			}

			if assert.Len(t, spans, 1) {
				assert.Equal(t, tt.wantSpan, spans[0].Name())
				assert.Equal(t, tt.wantSpanError, spans[0].Status().Code == codes.Error)
			}
		})
	}
}
