//go:build integration

package kafkax_test

import (
	"context"
	"log"
	"os"
	"testing"
	"time"

	"github.com/guttosm/go-observability/correlation"
	"github.com/guttosm/go-observability/internal/testkafka"
	"github.com/guttosm/go-observability/internal/testotel"
	"github.com/guttosm/go-observability/kafkax"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
)

// brokers of the Apache Kafka container (the version MSK runs in production) shared by the package's integration tests.
var brokers string

func TestMain(m *testing.M) {
	ctx := context.Background()

	container, broker, err := testkafka.Start(ctx)
	if err != nil {
		_ = container.Terminate(ctx)

		log.Fatalf("start kafka: %v", err)
	}

	brokers = broker

	code := m.Run()

	_ = container.Terminate(ctx)

	os.Exit(code)
}

func TestTraceThroughBroker(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		topic         string
		correlationID string
		headers       []kgo.RecordHeader
	}{
		{name: "trace and correlation survive the broker", topic: "it-transfers", correlationID: "corr-it-1"},
		{name: "application headers are kept", topic: "it-wallets", headers: []kgo.RecordHeader{{Key: "event_type", Value: []byte("wallet.created")}}},
		{name: "trace without correlation", topic: "it-kyc"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			kit := testotel.New(t)
			tracer := kafkax.New(kafkax.WithTracerProvider(kit.Provider), kafkax.WithPropagator(kit.Propagator))

			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			t.Cleanup(cancel)

			producer, err := kgo.NewClient(kgo.SeedBrokers(brokers), kgo.AllowAutoTopicCreation())
			require.NoError(t, err)
			t.Cleanup(producer.Close)

			produceCtx := ctx
			if tt.correlationID != "" {
				produceCtx = correlation.With(ctx, tt.correlationID)
			}

			record := &kgo.Record{Topic: tt.topic, Value: []byte(`{"ok":true}`), Headers: tt.headers}
			produceCtx, span := tracer.StartProduce(produceCtx, record)
			require.NoError(t, producer.ProduceSync(produceCtx, record).FirstErr())
			span.End()

			consumer, err := kgo.NewClient(kgo.SeedBrokers(brokers), kgo.ConsumeTopics(tt.topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
			require.NoError(t, err)
			t.Cleanup(consumer.Close)

			var fetched *kgo.Record

			for fetched == nil {
				fetches := consumer.PollFetches(ctx)
				require.NoError(t, ctx.Err(), "no record before the deadline")
				fetches.EachRecord(func(r *kgo.Record) { fetched = r })
			}

			consumed, consume := tracer.StartConsume(context.Background(), fetched)
			consume.End()

			spans := kit.Recorder.Ended()
			require.Len(t, spans, 2)
			assert.Equal(t, spans[0].SpanContext().TraceID(), spans[1].SpanContext().TraceID())
			assert.Equal(t, spans[0].SpanContext().SpanID(), spans[1].Parent().SpanID())
			assert.Equal(t, tt.correlationID, correlation.ID(consumed))

			for _, header := range tt.headers {
				assert.Equal(t, string(header.Value), kafkax.Carrier{Record: fetched}.Get(header.Key))
			}
		})
	}
}
