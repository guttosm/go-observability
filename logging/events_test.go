package logging_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"testing"
	"time"

	"github.com/guttosm/go-observability/config"
	"github.com/guttosm/go-observability/logging"
	"github.com/stretchr/testify/assert"
)

func TestDecision(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		level   slog.Level // the lowest level of the logger
		event   string
		outcome string
		reason  string
		attrs   []slog.Attr
		want    map[string]any // keys of the record and their values; nil means nothing is written
	}{
		{
			name: "a success is information", event: "login", outcome: logging.OutcomeSuccess,
			want: map[string]any{"level": "INFO", "msg": "login success", "evt": map[string]any{"name": "login", "outcome": "success"}},
		},
		{
			name: "a failure is a warning and says why", event: "login", outcome: logging.OutcomeFailure, reason: "account_locked",
			want: map[string]any{
				"level": "WARN", "msg": "login failure (account_locked)",
				"evt": map[string]any{"name": "login", "outcome": "failure", "reason": "account_locked"},
			},
		},
		{
			name: "a denial is a warning", event: "transfer.approval", outcome: logging.OutcomeDenied, reason: "limit_exceeded",
			want: map[string]any{
				"level": "WARN", "msg": "transfer.approval denied (limit_exceeded)",
				"evt": map[string]any{"name": "transfer.approval", "outcome": "denied", "reason": "limit_exceeded"},
			},
		},
		{
			name: "an outcome of the application is a warning", event: "signup", outcome: "pending_review",
			want: map[string]any{"level": "WARN", "msg": "signup pending_review", "evt": map[string]any{"name": "signup", "outcome": "pending_review"}},
		},
		{
			name: "attributes are added, and an evt group joins the one of the record", event: "login", outcome: logging.OutcomeSuccess,
			attrs: []slog.Attr{
				slog.Group("usr", slog.String("id", "u-1")),
				slog.Group("evt", slog.String("category", "authentication")),
				slog.String("client_id", "c-9"),
			},
			want: map[string]any{
				"evt": map[string]any{"name": "login", "outcome": "success", "category": "authentication"},
				"usr": map[string]any{"id": "u-1"}, "client_id": "c-9",
			},
		},
		{
			name: "a success below the level of the logger is not written", level: slog.LevelWarn,
			event: "login", outcome: logging.OutcomeSuccess,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer

			logger := logging.New(&buf, &config.Config{Service: config.ServiceConfig{Name: "api"}, Log: config.LogConfig{Level: tt.level}})

			logging.Decision(tracedContext(t), logger, tt.event, tt.outcome, tt.reason, tt.attrs...)

			record := decode(t, &buf)
			if tt.want == nil {
				assert.Nil(t, record)
				return
			}

			for key, want := range tt.want {
				assert.Equal(t, want, record[key], key)
			}

			assert.Equal(t, "api", record["service"])
			assert.NotEmpty(t, record["dd.trace_id"], "the record is written with the context")
			assert.Equal(t, 1, bytes.Count(buf.Bytes(), []byte(`"evt":`)))
		})
	}
}

// timeoutError is a network error that timed out, as net returns them.
type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

var _ net.Error = timeoutError{}

func TestDependencyFailure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		err         error
		attrs       []slog.Attr
		wantMessage string
		wantError   map[string]any
		want        map[string]any // more keys of the record
	}{
		{
			name:        "a deadline is a timeout",
			err:         fmt.Errorf("query: %w", context.DeadlineExceeded),
			wantMessage: "postgres insert_user timeout",
			wantError:   map[string]any{"message": "query: context deadline exceeded", "kind": "timeout"},
		},
		{
			name:        "a network timeout is a timeout",
			err:         &net.OpError{Op: "read", Net: "tcp", Err: timeoutError{}},
			wantMessage: "postgres insert_user timeout",
			wantError:   map[string]any{"message": "read tcp: i/o timeout", "kind": "timeout"},
		},
		{
			name:        "an os deadline is a timeout",
			err:         fmt.Errorf("read: %w", os.ErrDeadlineExceeded),
			wantMessage: "postgres insert_user timeout",
			wantError:   map[string]any{"message": "read: i/o timeout", "kind": "timeout"},
		},
		{
			name:        "a canceled context is canceled",
			err:         fmt.Errorf("query: %w", context.Canceled),
			wantMessage: "postgres insert_user canceled",
			wantError:   map[string]any{"message": "query: context canceled", "kind": "canceled"},
		},
		{
			name:        "any other error has its Go type, as logging.Err writes it",
			err:         &fs.PathError{Op: "open", Path: "ca.pem", Err: fs.ErrNotExist},
			wantMessage: "postgres insert_user *fs.PathError",
			wantError:   map[string]any{"message": "open ca.pem: file does not exist", "kind": "*fs.PathError"},
		},
		{
			name:        "a failure without an error is unknown",
			wantMessage: "postgres insert_user unknown",
			wantError:   map[string]any{"kind": "unknown"},
		},
		{
			name: "attributes are added, and their groups join the ones of the record",
			err:  errors.New("connection refused"),
			attrs: []slog.Attr{
				slog.Group("dependency", slog.String("host", "db-1")),
				slog.Group("error", slog.String("code", "08006")),
				slog.Int("attempt", 3),
			},
			wantMessage: "postgres insert_user *errors.errorString",
			wantError:   map[string]any{"message": "connection refused", "kind": "*errors.errorString", "code": "08006"},
			want: map[string]any{
				"dependency": map[string]any{"name": "postgres", "operation": "insert_user", "host": "db-1"},
				"attempt":    3.0,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer

			logging.DependencyFailure(tracedContext(t), logging.New(&buf, api()), "postgres", "insert_user", 1500*time.Millisecond, tt.err, tt.attrs...)

			record := decode(t, &buf)

			assert.Equal(t, "ERROR", record["level"])
			assert.Equal(t, tt.wantMessage, record["msg"])
			assert.Equal(t, tt.wantError, record["error"])
			assert.InDelta(t, 1.5e9, record["duration"], 0, "nanoseconds, as on the request line")
			assert.NotEmpty(t, record["dd.trace_id"], "the record is written with the context")

			if tt.want == nil {
				assert.Equal(t, map[string]any{"name": "postgres", "operation": "insert_user"}, record["dependency"])
			}

			for key, want := range tt.want {
				assert.Equal(t, want, record[key], key)
			}

			for _, key := range []string{`"dependency":`, `"error":`} {
				assert.Equal(t, 1, bytes.Count(buf.Bytes(), []byte(key)), key)
			}
		})
	}
}

func TestDependencyFailureBelowTheLevel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		level slog.Level
	}{
		{name: "a logger above error writes nothing", level: slog.LevelError + 4},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer

			logger := logging.New(&buf, &config.Config{Service: config.ServiceConfig{Name: "api"}, Log: config.LogConfig{Level: tt.level}})
			logging.DependencyFailure(context.Background(), logger, "postgres", "ping", time.Second, errors.New("down"))

			assert.Zero(t, buf.Len())
		})
	}
}

func TestMergeGroups(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		attrs []slog.Attr
		want  []slog.Attr
	}{
		{name: "nothing", attrs: nil, want: []slog.Attr{}},
		{
			name:  "attributes without a shared key are left as they are",
			attrs: []slog.Attr{slog.String("a", "1"), slog.Group("g", slog.Int("x", 1)), slog.String("a", "2")},
			want:  []slog.Attr{slog.String("a", "1"), slog.Group("g", slog.Int("x", 1)), slog.String("a", "2")},
		},
		{
			name: "groups with one key become the first of them, members in order",
			attrs: []slog.Attr{
				slog.Group("g", slog.Int("x", 1)), slog.String("a", "1"), slog.Group("g", slog.Int("y", 2)), slog.Group("g", slog.Int("z", 3)),
			},
			want: []slog.Attr{slog.Group("g", slog.Int("x", 1), slog.Int("y", 2), slog.Int("z", 3)), slog.String("a", "1")},
		},
		{
			name: "groups inside merged groups are merged too",
			attrs: []slog.Attr{
				slog.Group("network", slog.Group("client", slog.String("ip", "192.0.2.1"))),
				slog.Group("network", slog.Group("client", slog.String("asn", "AS64500")), slog.String("zone", "a")),
			},
			want: []slog.Attr{
				slog.Group("network", slog.Group("client", slog.String("ip", "192.0.2.1"), slog.String("asn", "AS64500")), slog.String("zone", "a")),
			},
		},
		{
			name:  "a group does not merge with an attribute that is not one",
			attrs: []slog.Attr{slog.String("g", "text"), slog.Group("g", slog.Int("x", 1))},
			want:  []slog.Attr{slog.String("g", "text"), slog.Group("g", slog.Int("x", 1))},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := logging.MergeGroups(tt.attrs)

			assert.Len(t, got, len(tt.want))

			for i := range min(len(got), len(tt.want)) {
				assert.True(t, tt.want[i].Equal(got[i]), "attribute %d: got %v, want %v", i, got[i], tt.want[i])
			}
		})
	}
}
