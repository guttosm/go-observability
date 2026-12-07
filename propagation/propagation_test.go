package propagation_test

import (
	"context"
	"maps"
	"testing"

	"github.com/guttosm/go-observability/correlation"
	"github.com/guttosm/go-observability/internal/testutil"
	"github.com/guttosm/go-observability/propagation"
	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/otel/trace"
)

func TestInjectExtract(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		correlationID   string
		existingHeaders map[string]string
		traced          bool
		wantCorrelation string
		wantTraceparent bool
	}{
		{name: "trace and correlation travel", correlationID: "corr-1", traced: true, wantCorrelation: "corr-1", wantTraceparent: true},
		{name: "producer correlation is kept", correlationID: "other", existingHeaders: map[string]string{correlation.MessageHeader: "from-producer"}, traced: true, wantCorrelation: "from-producer", wantTraceparent: true},
		{name: "no span writes no traceparent", correlationID: "corr-2", wantCorrelation: "corr-2"},
		{name: "nothing to carry", wantCorrelation: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			kit := testutil.NewOTel(t)
			propagator := propagation.New(kit.Propagator)

			ctx := context.Background()
			if tt.correlationID != "" {
				ctx = correlation.With(ctx, tt.correlationID)
			}

			var span trace.Span
			if tt.traced {
				ctx, span = kit.Provider.Tracer("test").Start(ctx, "parent")
				defer span.End()
			}

			headers := map[string]string{}
			maps.Copy(headers, tt.existingHeaders)

			propagator.InjectMap(ctx, headers)
			assert.Equal(t, tt.wantTraceparent, headers["traceparent"] != "")

			got := propagator.ExtractMap(context.Background(), headers)
			assert.Equal(t, tt.wantCorrelation, correlation.ID(got))

			if tt.traced {
				assert.Equal(t, span.SpanContext().TraceID(), trace.SpanContextFromContext(got).TraceID())
			}
		})
	}
}

func TestExtractMapEmpty(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		headers map[string]string
	}{
		{name: "nil", headers: nil},
		{name: "empty", headers: map[string]string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			assert.Equal(t, ctx, propagation.New(nil).ExtractMap(ctx, tt.headers))
		})
	}
}
