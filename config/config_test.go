package config

import (
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requiredEnv holds the settings that have no default.
func requiredEnv() map[string]string {
	return map[string]string{
		"DD_SERVICE": "ledger-service",
	}
}

// with returns a copy of env with the given keys set.
func with(env map[string]string, kv ...string) map[string]string {
	out := make(map[string]string, len(env)+len(kv)/2)
	maps.Copy(out, env)
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

// lookup turns a map into an os.LookupEnv replacement.
func lookup(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		v, ok := env[key]
		return v, ok
	}
}

// writeEnvFile writes content to a .env file in a directory of its own.
func writeEnvFile(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), ".env")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

func TestLoad(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		envFile     string // content of the .env file; empty means no file
		env         map[string]string
		serviceName string
		wantErr     []string
		check       func(t *testing.T, cfg *Config)
	}{
		{
			name: "defaults apply when only the required settings are set",
			env:  requiredEnv(),
			check: func(t *testing.T, cfg *Config) {
				assert.Equal(t, ServiceConfig{Name: "ledger-service"}, cfg.Service)
				assert.Equal(t, slog.LevelInfo, cfg.Log.Level)
				assert.False(t, cfg.Telemetry.Enabled(), "nothing is exported without an endpoint")
				assert.Empty(t, cfg.Telemetry.ResourceAttributes)
				assert.Equal(t, "8080", cfg.Server.Port)
				assert.Equal(t, 5*time.Second, cfg.Server.ReadHeaderTimeout)
				assert.Equal(t, 10*time.Second, cfg.Server.ReadTimeout)
				assert.Equal(t, 15*time.Second, cfg.Server.WriteTimeout)
				assert.Equal(t, 60*time.Second, cfg.Server.IdleTimeout)
				assert.Equal(t, 10*time.Second, cfg.Server.ShutdownTimeout)
			},
		},
		{
			name: "the settings the go-service chart sets are read",
			env: with(requiredEnv(),
				"DD_ENV", "production",
				"DD_VERSION", "sha-1a2b3c4",
				"DD_GIT_COMMIT_SHA", "1a2b3c4d",
				"DD_GIT_REPOSITORY_URL", "github.com/guttosm/digital-wallet",
				"OTEL_EXPORTER_OTLP_ENDPOINT", "http://10.0.0.7:4317",
				"OTEL_RESOURCE_ATTRIBUTES", "deployment.environment.name=production,team=pay%20ments",
				"LOG_LEVEL", "DEBUG",
				"SERVER_PORT", "9090",
				"SERVER_SHUTDOWN_TIMEOUT", "30s",
			),
			check: func(t *testing.T, cfg *Config) {
				assert.Equal(t, ServiceConfig{
					Name: "ledger-service", Env: "production", Version: "sha-1a2b3c4",
					CommitSHA: "1a2b3c4d", RepositoryURL: "github.com/guttosm/digital-wallet",
				}, cfg.Service)
				assert.Equal(t, slog.LevelDebug, cfg.Log.Level)
				assert.True(t, cfg.Telemetry.Enabled())
				assert.Equal(t, "http://10.0.0.7:4317", cfg.Telemetry.TracesEndpoint)
				assert.Equal(t, "http://10.0.0.7:4317", cfg.Telemetry.MetricsEndpoint)
				assert.Equal(t, map[string]string{"deployment.environment.name": "production", "team": "pay ments"}, cfg.Telemetry.ResourceAttributes)
				assert.Equal(t, "9090", cfg.Server.Port)
				assert.Equal(t, 30*time.Second, cfg.Server.ShutdownTimeout)
			},
		},
		{
			name: "a signal endpoint wins over the shared one",
			env: with(requiredEnv(),
				"OTEL_EXPORTER_OTLP_ENDPOINT", "http://agent:4317",
				"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "https://traces:4317",
			),
			check: func(t *testing.T, cfg *Config) {
				assert.Equal(t, "https://traces:4317", cfg.Telemetry.TracesEndpoint)
				assert.Equal(t, "http://agent:4317", cfg.Telemetry.MetricsEndpoint)
			},
		},
		{
			name: "OTEL_SDK_DISABLED turns the export off",
			env:  with(requiredEnv(), "OTEL_EXPORTER_OTLP_ENDPOINT", "http://agent:4317", "OTEL_SDK_DISABLED", "true"),
			check: func(t *testing.T, cfg *Config) {
				assert.True(t, cfg.Telemetry.Disabled)
				assert.False(t, cfg.Telemetry.Enabled())
			},
		},
		{
			name: "OTEL_SERVICE_NAME names the service when DD_SERVICE is not set",
			env:  map[string]string{"OTEL_SERVICE_NAME": "otel-name"},
			check: func(t *testing.T, cfg *Config) {
				assert.Equal(t, "otel-name", cfg.Service.Name)
			},
		},
		{
			name:        "DD_SERVICE wins over OTEL_SERVICE_NAME and the name of the binary",
			env:         with(requiredEnv(), "OTEL_SERVICE_NAME", "otel-name"),
			serviceName: "binary",
			check: func(t *testing.T, cfg *Config) {
				assert.Equal(t, "ledger-service", cfg.Service.Name)
			},
		},
		{
			name:        "the name of the binary is the last resort",
			env:         map[string]string{},
			serviceName: "binary",
			check: func(t *testing.T, cfg *Config) {
				assert.Equal(t, "binary", cfg.Service.Name)
			},
		},
		{
			name:    "the .env file is read",
			envFile: "DD_SERVICE=from-file\nDD_ENV=local\nLOG_LEVEL=warn\n",
			env:     map[string]string{},
			check: func(t *testing.T, cfg *Config) {
				assert.Equal(t, "from-file", cfg.Service.Name)
				assert.Equal(t, "local", cfg.Service.Env)
				assert.Equal(t, slog.LevelWarn, cfg.Log.Level)
			},
		},
		{
			name:    "the environment wins over the .env file",
			envFile: "DD_SERVICE=from-file\nLOG_LEVEL=warn\n",
			env:     with(requiredEnv(), "LOG_LEVEL", "error"),
			check: func(t *testing.T, cfg *Config) {
				assert.Equal(t, "ledger-service", cfg.Service.Name)
				assert.Equal(t, slog.LevelError, cfg.Log.Level)
			},
		},
		{
			name:    "every missing or invalid setting is reported at once",
			env:     map[string]string{"LOG_LEVEL": "loud", "OTEL_SDK_DISABLED": "maybe", "SERVER_READ_TIMEOUT": "soon", "SERVER_IDLE_TIMEOUT": "0s"},
			wantErr: []string{"DD_SERVICE is required", "LOG_LEVEL must be debug, info, warn or error", "OTEL_SDK_DISABLED must be true or false", "SERVER_READ_TIMEOUT must be a valid duration", "SERVER_IDLE_TIMEOUT must be a positive duration"},
		},
		{
			name:    "an endpoint that is not an http URL is rejected",
			env:     with(requiredEnv(), "OTEL_EXPORTER_OTLP_ENDPOINT", "10.0.0.7:4317"),
			wantErr: []string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"},
		},
		{
			name:    "a resource attribute that is not key=value is rejected",
			env:     with(requiredEnv(), "OTEL_RESOURCE_ATTRIBUTES", "team=pay,broken,=x"),
			wantErr: []string{`"broken" is not key=value`, `"=x" is not key=value`},
		},
		{
			name:    "an empty port is rejected",
			env:     with(requiredEnv(), "SERVER_PORT", " "),
			wantErr: []string{"SERVER_PORT is required"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			opts := Options{LookupEnv: lookup(tt.env), ServiceName: tt.serviceName}
			if tt.envFile != "" {
				opts.EnvFile = writeEnvFile(t, tt.envFile)
			}

			cfg, err := Load(opts)

			if len(tt.wantErr) > 0 {
				require.Error(t, err)
				assert.Nil(t, cfg)
				for _, want := range tt.wantErr {
					assert.ErrorContains(t, err, want)
				}
				return
			}

			require.NoError(t, err)
			tt.check(t, cfg)
		})
	}
}

func TestLoad_EnvFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		path    func(t *testing.T) string
		wantErr string
	}{
		{
			name: "a missing file is skipped",
			path: func(t *testing.T) string { return filepath.Join(t.TempDir(), ".env") },
		},
		{
			name: "a file that cannot be read is reported",
			path: func(t *testing.T) string {
				dir := filepath.Join(t.TempDir(), ".env")
				require.NoError(t, os.Mkdir(dir, 0o700))
				return dir
			},
			wantErr: "read ",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := Load(Options{EnvFile: tt.path(t), LookupEnv: lookup(requiredEnv())})

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, "ledger-service", cfg.Service.Name)
		})
	}
}

func TestParseLevel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    slog.Level
		wantErr bool
	}{
		{name: "info", input: "info", want: slog.LevelInfo},
		{name: "case insensitive", input: "DEBUG", want: slog.LevelDebug},
		{name: "warning alias", input: "warning", want: slog.LevelWarn},
		{name: "trimmed", input: " error ", want: slog.LevelError},
		{name: "empty is info", input: "", want: slog.LevelInfo},
		{name: "unknown", input: "loud", want: slog.LevelInfo, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseLevel(tt.input)

			assert.Equal(t, tt.wantErr, err != nil, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestTelemetryConfig_Enabled(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  TelemetryConfig
		want bool
	}{
		{name: "no endpoint", cfg: TelemetryConfig{}, want: false},
		{name: "traces only", cfg: TelemetryConfig{TracesEndpoint: "http://agent:4317"}, want: true},
		{name: "metrics only", cfg: TelemetryConfig{MetricsEndpoint: "http://agent:4317"}, want: true},
		{name: "disabled", cfg: TelemetryConfig{TracesEndpoint: "http://agent:4317", Disabled: true}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, tt.cfg.Enabled())
		})
	}
}
