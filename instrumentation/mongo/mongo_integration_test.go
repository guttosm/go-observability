//go:build integration

package mongo_test

import (
	"context"
	"log"
	"os"
	"testing"

	"github.com/guttosm/go-observability/instrumentation/mongo"
	"github.com/guttosm/go-observability/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go/modules/mongodb"
	"go.mongodb.org/mongo-driver/v2/bson"
	mongodriver "go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.opentelemetry.io/otel/codes"
)

// uri of the MongoDB container shared by the package's integration tests.
var uri string

func TestMain(m *testing.M) {
	ctx := context.Background()

	container, err := mongodb.Run(ctx, "mongo:8")
	if err != nil {
		log.Fatalf("start mongodb: %v", err)
	}

	if uri, err = container.ConnectionString(ctx); err != nil {
		log.Fatalf("mongodb uri: %v", err)
	}

	code := m.Run()

	_ = container.Terminate(ctx)

	os.Exit(code)
}

func TestMonitorAgainstMongo(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		run           func(ctx context.Context, db *mongodriver.Database) error
		wantSpans     []string
		wantSpanError bool
	}{
		{
			name: "insert then find",
			run: func(ctx context.Context, db *mongodriver.Database) error {
				if _, err := db.Collection("cpfs").InsertOne(ctx, bson.D{{Key: "cpf", Value: "52998224725"}}); err != nil {
					return err
				}

				return db.Collection("cpfs").FindOne(ctx, bson.D{{Key: "cpf", Value: "52998224725"}}).Err()
			},
			wantSpans: []string{"mongodb insert", "mongodb find"},
		},
		{
			name: "failing command marks the span",
			run: func(ctx context.Context, db *mongodriver.Database) error {
				return db.RunCommand(ctx, bson.D{{Key: "notACommand", Value: 1}}).Err()
			},
			wantSpans:     []string{"mongodb notACommand"},
			wantSpanError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			kit := testutil.NewOTel(t)

			client, err := mongodriver.Connect(options.Client().ApplyURI(uri).SetMonitor(mongo.Monitor(mongo.WithTracerProvider(kit.Provider))))
			require.NoError(t, err)
			t.Cleanup(func() { _ = client.Disconnect(context.Background()) })

			ctx, parent := kit.Provider.Tracer("test").Start(context.Background(), "request")
			_ = tt.run(ctx, client.Database("cpf_"+sanitize(t.Name())))
			parent.End()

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

// sanitize keeps the letters of a test name, for a database name per subtest.
func sanitize(name string) string {
	out := make([]rune, 0, len(name))
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			out = append(out, r)
		}
	}

	if len(out) > 40 {
		out = out[len(out)-40:]
	}

	return string(out)
}
