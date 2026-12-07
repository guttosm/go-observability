package mongo_test

import (
	"context"
	"errors"
	"testing"

	"github.com/guttosm/go-observability/instrumentation/mongo"
	"github.com/guttosm/go-observability/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

func TestMonitor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		inTrace        bool
		command        bson.D
		commandName    string
		failure        error
		wantSpan       string
		wantCollection string
		wantSpanError  bool
	}{
		{name: "outside a trace no span", command: bson.D{{Key: "find", Value: "cpfs"}}, commandName: "find"},
		{name: "find with collection", inTrace: true, command: bson.D{{Key: "find", Value: "cpfs"}}, commandName: "find", wantSpan: "mongodb find", wantCollection: "cpfs"},
		{name: "failed insert", inTrace: true, command: bson.D{{Key: "insert", Value: "cpfs"}}, commandName: "insert", failure: errors.New("timeout"), wantSpan: "mongodb insert", wantCollection: "cpfs", wantSpanError: true},
		{name: "command without collection", inTrace: true, command: bson.D{{Key: "ping", Value: 1}}, commandName: "ping", wantSpan: "mongodb ping"},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			kit := testutil.NewOTel(t)
			monitor := mongo.Monitor(mongo.WithTracerProvider(kit.Provider))

			raw, err := bson.Marshal(tt.command)
			require.NoError(t, err)

			ctx := context.Background()
			if tt.inTrace {
				var parent trace.Span

				ctx, parent = kit.Provider.Tracer("t").Start(ctx, "request")
				defer parent.End()
			}

			requestID := int64(i + 1)
			monitor.Started(ctx, &event.CommandStartedEvent{Command: raw, CommandName: tt.commandName, DatabaseName: "cpf", RequestID: requestID})

			finished := event.CommandFinishedEvent{RequestID: requestID, CommandName: tt.commandName}
			if tt.failure != nil {
				monitor.Failed(ctx, &event.CommandFailedEvent{CommandFinishedEvent: finished, Failure: tt.failure})
			} else {
				monitor.Succeeded(ctx, &event.CommandSucceededEvent{CommandFinishedEvent: finished})
			}

			spans := kit.Recorder.Ended()
			if tt.wantSpan == "" {
				assert.Empty(t, spans)
				return
			}

			require.Len(t, spans, 1)
			assert.Equal(t, tt.wantSpan, spans[0].Name())
			assert.Equal(t, tt.wantSpanError, spans[0].Status().Code == codes.Error)

			collection := ""
			for _, attr := range spans[0].Attributes() {
				if attr.Key == "db.collection.name" {
					collection = attr.Value.AsString()
				}
			}

			assert.Equal(t, tt.wantCollection, collection)
		})
	}
}

func TestUnknownRequestIsIgnored(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		finish func(m *event.CommandMonitor)
	}{
		{name: "succeeded", finish: func(m *event.CommandMonitor) {
			m.Succeeded(context.Background(), &event.CommandSucceededEvent{CommandFinishedEvent: event.CommandFinishedEvent{RequestID: 99}})
		}},
		{name: "failed", finish: func(m *event.CommandMonitor) {
			m.Failed(context.Background(), &event.CommandFailedEvent{CommandFinishedEvent: event.CommandFinishedEvent{RequestID: 99}, Failure: errors.New("x")})
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			kit := testutil.NewOTel(t)

			assert.NotPanics(t, func() { tt.finish(mongo.Monitor(mongo.WithTracerProvider(kit.Provider))) })
			assert.Empty(t, kit.Recorder.Ended())
		})
	}
}
