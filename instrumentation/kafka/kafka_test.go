package kafka_test

import (
	"context"
	"testing"

	"github.com/guttosm/go-observability/correlation"
	"github.com/guttosm/go-observability/instrumentation/kafka"
	"github.com/guttosm/go-observability/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/trace"
)

func TestProduceThenConsume(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		record          *kgo.Record
		correlationID   string
		wantCorrelation string
	}{
		{name: "trace and correlation continue", record: &kgo.Record{Topic: "transfers", Partition: 3, Offset: 7}, correlationID: "corr-1", wantCorrelation: "corr-1"},
		{name: "existing headers are kept", record: &kgo.Record{Topic: "wallets", Headers: []kgo.RecordHeader{{Key: "event_type", Value: []byte("created")}}}, wantCorrelation: ""},
		{name: "producer correlation header wins", record: &kgo.Record{Topic: "kyc", Headers: []kgo.RecordHeader{{Key: correlation.MessageHeader, Value: []byte("original")}}}, correlationID: "other", wantCorrelation: "original"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			kit := testutil.NewOTel(t)
			tracer := kafka.New(kafka.WithTracerProvider(kit.Provider), kafka.WithPropagator(kit.Propagator))
			headersBefore := len(tt.record.Headers)

			ctx := context.Background()
			if tt.correlationID != "" {
				ctx = correlation.With(ctx, tt.correlationID)
			}

			_, produce := tracer.StartProduce(ctx, tt.record)
			produce.End()

			consumed, consume := tracer.StartConsume(context.Background(), tt.record)
			consume.End()

			spans := kit.Recorder.Ended()
			require.Len(t, spans, 2)
			assert.Equal(t, "publish "+tt.record.Topic, spans[0].Name())
			assert.Equal(t, trace.SpanKindProducer, spans[0].SpanKind())
			assert.Equal(t, "process "+tt.record.Topic, spans[1].Name())
			assert.Equal(t, trace.SpanKindConsumer, spans[1].SpanKind())
			assert.Equal(t, spans[0].SpanContext().SpanID(), spans[1].Parent().SpanID())
			assert.Equal(t, tt.wantCorrelation, correlation.ID(consumed))
			assert.GreaterOrEqual(t, len(tt.record.Headers), headersBefore+1)
		})
	}
}

func TestCarrier(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		headers  []kgo.RecordHeader
		set      [][2]string
		key      string
		want     string
		wantKeys int
	}{
		{name: "set adds", set: [][2]string{{"a", "1"}}, key: "a", want: "1", wantKeys: 1},
		{name: "set replaces", set: [][2]string{{"a", "1"}, {"a", "2"}}, key: "a", want: "2", wantKeys: 1},
		{name: "get returns the last duplicate", headers: []kgo.RecordHeader{{Key: "a", Value: []byte("1")}, {Key: "a", Value: []byte("2")}}, key: "a", want: "2", wantKeys: 2},
		{name: "missing key", key: "missing", want: "", wantKeys: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			carrier := kafka.Carrier{Record: &kgo.Record{Headers: tt.headers}}
			for _, kv := range tt.set {
				carrier.Set(kv[0], kv[1])
			}

			assert.Equal(t, tt.want, carrier.Get(tt.key))
			assert.Len(t, carrier.Keys(), tt.wantKeys)
		})
	}
}
