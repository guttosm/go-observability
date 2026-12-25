package logging_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"testing"

	"github.com/guttosm/go-observability/correlation"
	"github.com/guttosm/go-observability/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// secret is what the redaction tests log as the value of a denied key: it must never be written.
const secret = "S3cr3t-MARKER"

// credentials is a value that describes itself to the logger, as a type of an application may.
type credentials struct{ user, password string }

func (c credentials) LogValue() slog.Value {
	return slog.GroupValue(slog.String("user", c.user), slog.String("password", c.password))
}

func TestRedaction(t *testing.T) {
	t.Parallel()

	masked := logging.RedactedValue

	tests := []struct {
		name string
		opts []logging.Option
		log  func(ctx context.Context, l *slog.Logger)
		in   string         // the group of the record that want describes; the record itself when empty
		want map[string]any // keys and their values
		// leaks says the secret is expected in the record: the guard is off, or the key allowed.
		leaks bool
	}{
		{
			name: "the default deny words",
			log: func(ctx context.Context, l *slog.Logger) {
				l.InfoContext(ctx, "x", "password", secret, "passwd", secret, "secret", secret, "token", secret,
					"authorization", secret, "cookie", secret, "api_key", secret, "apikey", secret, "cpf", secret,
					"email", secret, "ssn", secret, "card_number", secret)
			},
			want: map[string]any{
				"password": masked, "passwd": masked, "secret": masked, "token": masked, "authorization": masked,
				"cookie": masked, "api_key": masked, "apikey": masked, "cpf": masked, "email": masked, "ssn": masked,
				"card_number": masked,
			},
		},
		{
			name: "a deny word as one word of the key",
			log: func(ctx context.Context, l *slog.Logger) {
				l.InfoContext(ctx, "x", "refresh_token", secret, "user.email", secret, "client_secret", secret,
					"set-cookie", secret, "x_api_key", secret, "billing.card_number", secret, "old-password-hash", secret)
			},
			want: map[string]any{
				"refresh_token": masked, "user.email": masked, "client_secret": masked, "set-cookie": masked,
				"x_api_key": masked, "billing.card_number": masked, "old-password-hash": masked,
			},
		},
		{
			name: "the case of the key does not matter",
			log: func(ctx context.Context, l *slog.Logger) {
				l.InfoContext(ctx, "x", "Password", secret, "REFRESH_TOKEN", secret, "User.Email", secret, "X-Api-Key", secret)
			},
			want: map[string]any{"Password": masked, "REFRESH_TOKEN": masked, "User.Email": masked, "X-Api-Key": masked},
		},
		{
			name: "keys that describe a secret without holding it pass",
			log: func(ctx context.Context, l *slog.Logger) {
				l.InfoContext(ctx, "x", "email_hmac", "9f2c", "token_type", "Bearer", "token_id", "t-1", "password_length", 12,
					"token_ttl", "15m", "token_expires", "2030-01-01", "cookie_bytes", 512, "email_count", 3, "Token_Type", "DPoP")
			},
			want: map[string]any{
				"email_hmac": "9f2c", "token_type": "Bearer", "token_id": "t-1", "password_length": 12.0, "token_ttl": "15m",
				"token_expires": "2030-01-01", "cookie_bytes": 512.0, "email_count": 3.0, "Token_Type": "DPoP",
			},
		},
		{
			name: "keys that only look like a deny word pass",
			log: func(ctx context.Context, l *slog.Logger) {
				l.InfoContext(ctx, "x", "secretary", "ada", "tokenizer", "bpe", "emails_sent", 2, "apikeys", 1, "api", "v1", "key", "k", "card", "visa")
			},
			want: map[string]any{
				"secretary": "ada", "tokenizer": "bpe", "emails_sent": 2.0, "apikeys": 1.0, "api": "v1", "key": "k", "card": "visa",
			},
		},
		{
			name: "the standard attributes are untouched",
			log: func(ctx context.Context, l *slog.Logger) {
				l.ErrorContext(correlation.With(ctx, "corr-1"), "HTTP request",
					slog.Group("http", slog.String("method", "POST"), slog.Int("status_code", 401),
						slog.Group("url_details", slog.String("path", "/login")),
						slog.Group("request", slog.String("content_type", "application/json"), slog.Int("body_bytes", 64),
							slog.Any("fields", []string{"email", "password"}), slog.Any("query_keys", []string{"token"}))),
					slog.Group("error", slog.String("message", "password: min=8"), slog.String("kind", "validation"),
						slog.String("code", "invalid_credentials"), slog.Any("fields", []string{"password:min=8"})),
					slog.Group("usr", slog.String("id", "u-1"), slog.String("email_hmac", "9f2c")),
					slog.Group("evt", slog.String("name", "login"), slog.String("outcome", "failure"), slog.String("reason", "bad_password")),
					slog.Group("network", slog.Group("client", slog.String("ip", "192.0.2.1"))),
					slog.Int64("duration", 1200),
				)
			},
			want: map[string]any{
				"http": map[string]any{
					"method": "POST", "status_code": 401.0, "url_details": map[string]any{"path": "/login"},
					"request": map[string]any{
						"content_type": "application/json", "body_bytes": 64.0,
						"fields": []any{"email", "password"}, "query_keys": []any{"token"},
					},
				},
				"error": map[string]any{
					"message": "password: min=8", "kind": "validation", "code": "invalid_credentials", "fields": []any{"password:min=8"},
				},
				"usr":            map[string]any{"id": "u-1", "email_hmac": "9f2c"},
				"evt":            map[string]any{"name": "login", "outcome": "failure", "reason": "bad_password"},
				"network":        map[string]any{"client": map[string]any{"ip": "192.0.2.1"}},
				"duration":       1200.0,
				"correlation_id": "corr-1",
				"service":        "api",
				"trace_id":       "0102030405060708090a0b0c0d0e0f10",
			},
		},
		{
			name: "a denied key at any depth of a group",
			log: func(ctx context.Context, l *slog.Logger) {
				l.InfoContext(ctx, "x", slog.Group("usr", slog.String("id", "u-1"), slog.String("email", secret),
					slog.Group("session", slog.String("refresh_token", secret), slog.Int("count", 2))))
			},
			want: map[string]any{"usr": map[string]any{
				"id": "u-1", "email": masked, "session": map[string]any{"refresh_token": masked, "count": 2.0},
			}},
		},
		{
			name: "a group with a denied key is masked whole",
			log: func(ctx context.Context, l *slog.Logger) {
				l.InfoContext(ctx, "x", slog.Group("authorization", slog.String("scheme", "Bearer"), slog.String("value", secret)), "ok", true)
			},
			want: map[string]any{"authorization": masked, "ok": true},
		},
		{
			name: "a value of another kind is masked as well",
			log: func(ctx context.Context, l *slog.Logger) {
				l.InfoContext(ctx, "x", slog.Int("cpf", 52998224725), slog.Any("token", []string{secret}), slog.Any("secret", []byte(secret)))
			},
			want: map[string]any{"cpf": masked, "token": masked, "secret": masked},
		},
		{
			name: "the attributes of a derived logger",
			log: func(ctx context.Context, l *slog.Logger) {
				l.With("api_key", secret, "component", "relay").With(slog.Group("smtp", slog.String("password", secret))).InfoContext(ctx, "x", "n", 1)
			},
			want: map[string]any{"api_key": masked, "component": "relay", "smtp": map[string]any{"password": masked}, "n": 1.0},
		},
		{
			name: "attributes under the group of a derived logger",
			log: func(ctx context.Context, l *slog.Logger) {
				l.WithGroup("mail").With("token", secret).InfoContext(ctx, "x", "email", secret, "template", "welcome")
			},
			in:   "mail",
			want: map[string]any{"token": masked, "email": masked, "template": "welcome"},
		},
		{
			name: "everything under a derived group with a denied name",
			log: func(ctx context.Context, l *slog.Logger) {
				l.WithGroup("secret").With("value", secret).InfoContext(ctx, "x", "other", secret,
					slog.Group("nested", slog.String("deep", secret)), slog.Group("", slog.String("inline", secret)))
			},
			in:   "secret",
			want: map[string]any{"value": masked, "other": masked, "nested": masked, "inline": masked},
		},
		{
			name: "what a LogValuer returns",
			log: func(ctx context.Context, l *slog.Logger) {
				l.InfoContext(ctx, "x", "login", credentials{user: "ada", password: secret}, "attempt", 2)
			},
			want: map[string]any{"login": map[string]any{"user": "ada", "password": masked}, "attempt": 2.0},
		},
		{
			name: "what a LogValuer returns under a derived logger",
			log: func(ctx context.Context, l *slog.Logger) {
				l.With("login", credentials{user: "ada", password: secret}).InfoContext(ctx, "x")
			},
			want: map[string]any{"login": map[string]any{"user": "ada", "password": masked}},
		},
		{
			name: "more deny words",
			opts: []logging.Option{logging.WithRedaction("Pix_Key", "iban")},
			log: func(ctx context.Context, l *slog.Logger) {
				l.InfoContext(ctx, "x", "pix_key", secret, "payer.pix_key", secret, "iban", secret, "password", secret, "pix", "on", "iban_type", "br")
			},
			want: map[string]any{"pix_key": masked, "payer.pix_key": masked, "iban": masked, "password": masked, "pix": "on", "iban_type": "br"},
		},
		{
			name: "allowed keys pass, whatever their case",
			opts: []logging.Option{logging.WithAllowedKeys("email_template", "Token")},
			log: func(ctx context.Context, l *slog.Logger) {
				l.InfoContext(ctx, "x", "email_template", secret, "token", secret, "refresh_token", "still-masked", "email", "still-masked")
			},
			want:  map[string]any{"email_template": secret, "token": secret, "refresh_token": masked, "email": masked},
			leaks: true,
		},
		{
			name: "without the guard nothing is masked",
			opts: []logging.Option{logging.WithoutRedaction()},
			log: func(ctx context.Context, l *slog.Logger) {
				l.With("api_key", secret).InfoContext(ctx, "x", "password", secret)
			},
			want:  map[string]any{"api_key": secret, "password": secret},
			leaks: true,
		},
		{
			name: "the last of the redaction options decides",
			opts: []logging.Option{logging.WithoutRedaction(), logging.WithRedaction()},
			log:  func(ctx context.Context, l *slog.Logger) { l.InfoContext(ctx, "x", "password", secret) },
			want: map[string]any{"password": masked},
		},
		{
			name: "errors and empty attributes are handled as before",
			log: func(ctx context.Context, l *slog.Logger) {
				l.ErrorContext(ctx, "x", logging.Err(io.ErrUnexpectedEOF), "cause", io.EOF, slog.Attr{}, "password", secret)
			},
			want: map[string]any{
				"error": map[string]any{"message": "unexpected EOF", "kind": "*errors.errorString"}, "cause": "EOF", "password": masked,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer

			logger := logging.New(&buf, api(), append([]logging.Option{logging.WithEnrichers(correlation.Enricher())}, tt.opts...)...)
			tt.log(tracedContext(t), logger)

			record := decode(t, &buf)
			require.NotNil(t, record)

			if tt.in != "" {
				record, _ = record[tt.in].(map[string]any)
			}

			for key, want := range tt.want {
				assert.Equal(t, want, record[key], key)
			}

			assert.Equal(t, tt.leaks, strings.Contains(buf.String(), secret), buf.String())
		})
	}
}

// allocationsPerRecord returns the mean number of allocations of one call of log.
//
// It is testing.AllocsPerRun without the rounding. The handler under the guard takes its buffers
// from a sync.Pool, and with the race detector a pool drops a share of what is put back: the
// allocations of a record are then not a whole number, and two rounded means of the same cost
// can differ by one.
func allocationsPerRecord(log func()) float64 {
	const records = 2000

	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))

	log() // the first record pays for what is built once

	var before, after runtime.MemStats

	runtime.ReadMemStats(&before)

	for range records {
		log()
	}

	runtime.ReadMemStats(&after)

	return float64(after.Mallocs-before.Mallocs) / records
}

// TestRedactionDoesNotAllocate holds the guard to its cost: a record without a denied key is
// passed on as it is, with the allocations of the bare handler and not one more.
//
//nolint:paralleltest // the allocations of the whole process are counted
func TestRedactionDoesNotAllocate(t *testing.T) {
	tests := []struct {
		name string
		log  func(ctx context.Context, l *slog.Logger)
	}{
		{
			name: "a request line",
			log: func(ctx context.Context, l *slog.Logger) {
				l.LogAttrs(ctx, slog.LevelInfo, "HTTP request",
					slog.Group("http", slog.String("method", "POST"), slog.String("route", "/login"), slog.Int("status_code", 200),
						slog.Group("url_details", slog.String("path", "/login"))),
					slog.Int64("duration", 1200),
					slog.Group("network", slog.Group("client", slog.String("ip", "192.0.2.1"))),
				)
			},
		},
		{
			name: "keys in upper case and safe suffixes",
			log: func(ctx context.Context, l *slog.Logger) {
				l.LogAttrs(ctx, slog.LevelInfo, "x", slog.String("Token_Type", "Bearer"), slog.String("usr.email_hmac", "9f2c"),
					slog.String("X-Request-ID", "r-1"), slog.Int("password_length", 12))
			},
		},
	}

	for _, tt := range tests {
		//nolint:paralleltest // as the test: the allocations of the whole process are counted
		t.Run(tt.name, func(t *testing.T) {
			ctx := tracedContext(t)
			bare := logging.New(io.Discard, api(), logging.WithoutRedaction())
			guarded := logging.New(io.Discard, api())

			want := allocationsPerRecord(func() { tt.log(ctx, bare) })
			got := allocationsPerRecord(func() { tt.log(ctx, guarded) })

			// One allocation more per record is a difference of one: half of it is far above
			// what the pool adds to either mean, and below any allocation of the guard.
			assert.InDelta(t, want, got, 0.5, "allocations per record: %v with the guard, %v without", got, want)
		})
	}
}

// BenchmarkRedaction compares a logger with the redaction guard to one without it.
//
//	go test ./logging -run '^$' -bench BenchmarkRedaction -benchmem
func BenchmarkRedaction(b *testing.B) {
	requestLine := func(ctx context.Context, l *slog.Logger) {
		l.LogAttrs(ctx, slog.LevelInfo, "HTTP request",
			slog.Group("http", slog.String("method", "POST"), slog.String("route", "/login"), slog.Int("status_code", 200),
				slog.Group("url_details", slog.String("path", "/login"))),
			slog.Int64("duration", 1200),
			slog.Group("network", slog.Group("client", slog.String("ip", "192.0.2.1"))),
		)
	}

	withSecret := func(ctx context.Context, l *slog.Logger) {
		l.LogAttrs(ctx, slog.LevelInfo, "login",
			slog.Group("usr", slog.String("id", "u-1"), slog.String("email", secret)),
			slog.String("refresh_token", secret),
			slog.Int64("duration", 1200),
		)
	}

	benchmarks := []struct {
		name string
		opts []logging.Option
		log  func(ctx context.Context, l *slog.Logger)
	}{
		{name: "no_denied_key/bare", opts: []logging.Option{logging.WithoutRedaction()}, log: requestLine},
		{name: "no_denied_key/guarded", log: requestLine},
		{name: "denied_key/bare", opts: []logging.Option{logging.WithoutRedaction()}, log: withSecret},
		{name: "denied_key/guarded", log: withSecret},
	}

	for _, bm := range benchmarks {
		b.Run(bm.name, func(b *testing.B) {
			logger := logging.New(io.Discard, api(), bm.opts...)
			ctx := context.Background()

			b.ReportAllocs()

			for b.Loop() {
				bm.log(ctx, logger)
			}
		})
	}
}
