//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"log"
	"os"
	"testing"

	"github.com/guttosm/go-observability/instrumentation/postgres"
	"github.com/guttosm/go-observability/internal/testutil"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"go.opentelemetry.io/otel/codes"
)

// dsn of the PostgreSQL container shared by the package's integration tests.
var dsn string

func TestMain(m *testing.M) {
	ctx := context.Background()

	container, err := tcpostgres.Run(ctx, "postgres:17-alpine",
		tcpostgres.WithDatabase("ledger"), tcpostgres.WithUsername("test"), tcpostgres.WithPassword("test"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		log.Fatalf("start postgres: %v", err)
	}

	if dsn, err = container.ConnectionString(ctx, "sslmode=disable"); err != nil {
		log.Fatalf("postgres dsn: %v", err)
	}

	code := m.Run()

	_ = container.Terminate(ctx)

	os.Exit(code)
}

func TestTracerAgainstPostgres(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		run           func(ctx context.Context, pool *pgxpool.Pool) error
		wantSpans     []string
		wantSpanError bool
		wantErr       bool
	}{
		{
			name: "select is traced",
			run: func(ctx context.Context, p *pgxpool.Pool) error {
				var n int
				return p.QueryRow(ctx, "SELECT 1").Scan(&n)
			},
			wantSpans: []string{"postgresql SELECT"},
		},
		{
			name: "create, insert and query in one trace",
			run: func(ctx context.Context, p *pgxpool.Pool) error {
				if _, err := p.Exec(ctx, "CREATE TEMP TABLE IF NOT EXISTS t (a int)"); err != nil {
					return err
				}

				_, err := p.Exec(ctx, "-- seed\nINSERT INTO pg_temp.t VALUES (1)")

				return err
			},
			wantSpans: []string{"postgresql CREATE", "postgresql INSERT"},
		},
		{
			name: "failing statement marks the span",
			run: func(ctx context.Context, p *pgxpool.Pool) error {
				_, err := p.Exec(ctx, "SELECT * FROM missing_table")
				return err
			},
			wantSpans:     []string{"postgresql SELECT"},
			wantSpanError: true,
			wantErr:       true,
		},
		{
			name: "no rows is not an error on the span",
			run: func(ctx context.Context, p *pgxpool.Pool) error {
				var n int
				err := p.QueryRow(ctx, "SELECT 1 WHERE false").Scan(&n)
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}

				return err
			},
			wantSpans: []string{"postgresql SELECT"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			kit := testutil.NewOTel(t)

			config, err := pgxpool.ParseConfig(dsn)
			require.NoError(t, err)

			config.ConnConfig.Tracer = postgres.New("ledger", postgres.WithTracerProvider(kit.Provider))
			config.MaxConns = 1

			pool, err := pgxpool.NewWithConfig(context.Background(), config)
			require.NoError(t, err)
			t.Cleanup(pool.Close)

			ctx, parent := kit.Provider.Tracer("test").Start(context.Background(), "request")

			err = tt.run(ctx, pool)
			parent.End()

			assert.Equal(t, tt.wantErr, err != nil, err)

			var names []string

			var failed bool

			for _, span := range kit.Recorder.Ended() {
				if span.Name() == "request" {
					continue
				}

				names = append(names, span.Name())
				assert.Equal(t, parent.SpanContext().TraceID(), span.SpanContext().TraceID())
				failed = failed || span.Status().Code == codes.Error
			}

			assert.Equal(t, tt.wantSpans, names)
			assert.Equal(t, tt.wantSpanError, failed)
		})
	}
}
