// Package config loads the observability settings of a service from the environment and an
// optional .env file, the same way the services load the rest of their configuration.
//
// In Kubernetes the helm-charts go-service chart sets every variable read here.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
)

// Config holds the observability settings of a service.
type Config struct {
	Service   ServiceConfig
	Log       LogConfig
	Telemetry TelemetryConfig
	Server    ServerConfig
}

// ServiceConfig identifies the running service the way every log, trace and metric names it: the
// Datadog unified service tags plus the git commit that built it.
//
// Fields:
//   - Name: the service name, the service tag. DD_SERVICE, then OTEL_SERVICE_NAME, then
//     Options.ServiceName.
//   - Env: the deployment environment, the env tag, such as production or local. Optional.
//   - Version: the version deployed, the version tag, such as sha-1a2b3c4. Optional.
//   - CommitSHA: the git commit the binary was built from, for the Datadog source code links. Optional.
//   - RepositoryURL: the git repository of the source, such as github.com/org/repo. Optional.
type ServiceConfig struct {
	Name          string
	Env           string
	Version       string
	CommitSHA     string
	RepositoryURL string
}

// LogConfig holds the settings of the logger.
//
// Fields:
//   - Level: the lowest level written.
type LogConfig struct {
	Level slog.Level
}

// TelemetryConfig tells where traces and metrics are exported over OTLP/gRPC.
//
// Fields:
//   - TracesEndpoint: OTEL_EXPORTER_OTLP_TRACES_ENDPOINT, then OTEL_EXPORTER_OTLP_ENDPOINT.
//     Empty exports no trace.
//   - MetricsEndpoint: OTEL_EXPORTER_OTLP_METRICS_ENDPOINT, then OTEL_EXPORTER_OTLP_ENDPOINT.
//     Empty exports no metric.
//   - Disabled: OTEL_SDK_DISABLED is true: nothing is exported, whatever the endpoints.
//   - ResourceAttributes: OTEL_RESOURCE_ATTRIBUTES, added to every span and metric.
type TelemetryConfig struct {
	TracesEndpoint     string
	MetricsEndpoint    string
	Disabled           bool
	ResourceAttributes map[string]string
}

// Enabled reports whether anything is exported.
func (c TelemetryConfig) Enabled() bool {
	return !c.Disabled && (c.TracesEndpoint != "" || c.MetricsEndpoint != "")
}

// ServerConfig holds the HTTP server settings.
type ServerConfig struct {
	Port              string
	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
	ShutdownTimeout   time.Duration
}

// Options tells Load where the settings come from.
//
// Fields:
//   - EnvFile: path of a .env file. Empty, or a file that does not exist, is skipped.
//   - LookupEnv: reads one environment variable, such as os.LookupEnv. Its values win over the file.
//   - ServiceName: the service name when neither DD_SERVICE nor OTEL_SERVICE_NAME is set, usually
//     the name of the binary.
type Options struct {
	EnvFile     string
	LookupEnv   func(key string) (string, bool)
	ServiceName string
}

// Setting keys. The DD_* names are the ones the Datadog Agent and the go-service chart use, the
// OTEL_* names the ones the OpenTelemetry specification defines.
const (
	keyService                 = "DD_SERVICE"
	keyEnv                     = "DD_ENV"
	keyVersion                 = "DD_VERSION"
	keyGitCommitSHA            = "DD_GIT_COMMIT_SHA"
	keyGitRepositoryURL        = "DD_GIT_REPOSITORY_URL"
	keyOTelServiceName         = "OTEL_SERVICE_NAME"
	keyLogLevel                = "LOG_LEVEL"
	keyOTLPEndpoint            = "OTEL_EXPORTER_OTLP_ENDPOINT"
	keyOTLPTracesEndpoint      = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	keyOTLPMetricsEndpoint     = "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"
	keyOTelSDKDisabled         = "OTEL_SDK_DISABLED"
	keyOTelResourceAttributes  = "OTEL_RESOURCE_ATTRIBUTES"
	keyServerPort              = "SERVER_PORT"
	keyServerReadHeaderTimeout = "SERVER_READ_HEADER_TIMEOUT"
	keyServerReadTimeout       = "SERVER_READ_TIMEOUT"
	keyServerWriteTimeout      = "SERVER_WRITE_TIMEOUT"
	keyServerIdleTimeout       = "SERVER_IDLE_TIMEOUT"
	keyServerShutdownTimeout   = "SERVER_SHUTDOWN_TIMEOUT"
)

// keys lists every setting, so each one can be read from the environment.
var keys = []string{
	keyService, keyEnv, keyVersion, keyGitCommitSHA, keyGitRepositoryURL, keyOTelServiceName,
	keyLogLevel,
	keyOTLPEndpoint, keyOTLPTracesEndpoint, keyOTLPMetricsEndpoint, keyOTelSDKDisabled, keyOTelResourceAttributes,
	keyServerPort, keyServerReadHeaderTimeout, keyServerReadTimeout, keyServerWriteTimeout,
	keyServerIdleTimeout, keyServerShutdownTimeout,
}

// defaults are used when neither the environment nor the file sets a key.
var defaults = map[string]any{
	keyLogLevel:                "info",
	keyOTelSDKDisabled:         "false",
	keyServerPort:              "8080",
	keyServerReadHeaderTimeout: "5s",
	keyServerReadTimeout:       "10s",
	keyServerWriteTimeout:      "15s",
	keyServerIdleTimeout:       "60s",
	keyServerShutdownTimeout:   "10s",
}

// Load reads the configuration and checks it.
//
// Parameters:
//   - opts: where to read from. Environment variables win over the .env file, which wins over the defaults.
//
// Returns:
//   - *Config: the configuration, only when every setting is valid.
//   - error: every missing or invalid setting, joined.
func Load(opts Options) (*Config, error) {
	v := viper.New()

	for key, value := range defaults {
		v.SetDefault(key, value)
	}

	if opts.EnvFile != "" {
		v.SetConfigFile(opts.EnvFile)
		v.SetConfigType("env")

		if err := v.ReadInConfig(); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("read %s: %w", opts.EnvFile, err)
		}
	}

	if opts.LookupEnv != nil {
		for _, key := range keys {
			if value, ok := opts.LookupEnv(key); ok {
				v.Set(key, value)
			}
		}
	}

	var errs []error

	durations := make(map[string]time.Duration, len(durationKeys))
	for _, key := range durationKeys {
		duration, err := time.ParseDuration(v.GetString(key))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s must be a valid duration: %w", key, err))
			duration = time.Second
		}
		durations[key] = duration
	}

	level, err := parseLevel(v.GetString(keyLogLevel))
	if err != nil {
		errs = append(errs, err)
	}

	disabled, err := strconv.ParseBool(strings.TrimSpace(v.GetString(keyOTelSDKDisabled)))
	if err != nil {
		errs = append(errs, fmt.Errorf("%s must be true or false: %w", keyOTelSDKDisabled, err))
	}

	attributes, err := parseResourceAttributes(v.GetString(keyOTelResourceAttributes))
	if err != nil {
		errs = append(errs, err)
	}

	endpoint := trimmed(v, keyOTLPEndpoint)

	cfg := &Config{
		Service: ServiceConfig{
			Name:          first(trimmed(v, keyService), trimmed(v, keyOTelServiceName), strings.TrimSpace(opts.ServiceName)),
			Env:           trimmed(v, keyEnv),
			Version:       trimmed(v, keyVersion),
			CommitSHA:     trimmed(v, keyGitCommitSHA),
			RepositoryURL: trimmed(v, keyGitRepositoryURL),
		},
		Log: LogConfig{
			Level: level,
		},
		Telemetry: TelemetryConfig{
			TracesEndpoint:     first(trimmed(v, keyOTLPTracesEndpoint), endpoint),
			MetricsEndpoint:    first(trimmed(v, keyOTLPMetricsEndpoint), endpoint),
			Disabled:           disabled,
			ResourceAttributes: attributes,
		},
		Server: ServerConfig{
			Port:              trimmed(v, keyServerPort),
			ReadHeaderTimeout: durations[keyServerReadHeaderTimeout],
			ReadTimeout:       durations[keyServerReadTimeout],
			WriteTimeout:      durations[keyServerWriteTimeout],
			IdleTimeout:       durations[keyServerIdleTimeout],
			ShutdownTimeout:   durations[keyServerShutdownTimeout],
		},
	}

	errs = append(errs, cfg.validate())
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	return cfg, nil
}

// validate reports every missing or invalid setting at once.
func (c *Config) validate() error {
	var errs []error

	if c.Service.Name == "" {
		errs = append(errs, fmt.Errorf("%s is required (or %s, or Options.ServiceName)", keyService, keyOTelServiceName))
	}

	if c.Server.Port == "" {
		errs = append(errs, fmt.Errorf("%s is required", keyServerPort))
	}

	endpoints := []struct {
		key   string
		value string
	}{
		{keyOTLPTracesEndpoint, c.Telemetry.TracesEndpoint},
		{keyOTLPMetricsEndpoint, c.Telemetry.MetricsEndpoint},
	}
	for _, e := range endpoints {
		if e.value != "" && !validEndpoint(e.value) {
			errs = append(errs, fmt.Errorf("%s: %q is not an http:// or https:// URL with a host", e.key, e.value))
		}
	}

	positive := []struct {
		key   string
		value time.Duration
	}{
		{keyServerReadHeaderTimeout, c.Server.ReadHeaderTimeout},
		{keyServerReadTimeout, c.Server.ReadTimeout},
		{keyServerWriteTimeout, c.Server.WriteTimeout},
		{keyServerIdleTimeout, c.Server.IdleTimeout},
		{keyServerShutdownTimeout, c.Server.ShutdownTimeout},
	}
	for _, p := range positive {
		if p.value <= 0 {
			errs = append(errs, fmt.Errorf("%s must be a positive duration", p.key))
		}
	}

	return errors.Join(errs...)
}

var durationKeys = []string{
	keyServerReadHeaderTimeout, keyServerReadTimeout, keyServerWriteTimeout,
	keyServerIdleTimeout, keyServerShutdownTimeout,
}

// parseLevel reads a level name: debug, info, warn (or warning) or error, in any case. Empty
// is info.
func parseLevel(name string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}

	return slog.LevelInfo, fmt.Errorf("%s must be debug, info, warn or error, not %q", keyLogLevel, name)
}

// parseResourceAttributes parses OTEL_RESOURCE_ATTRIBUTES as the OpenTelemetry specification
// defines it: comma-separated key=value pairs, values URL-encoded.
func parseResourceAttributes(value string) (map[string]string, error) {
	attributes := map[string]string{}

	var errs []error
	for _, entry := range splitList(value) {
		key, raw, ok := strings.Cut(entry, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			errs = append(errs, fmt.Errorf("%s: %q is not key=value", keyOTelResourceAttributes, entry))
			continue
		}

		decoded, err := url.PathUnescape(strings.TrimSpace(raw))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %q: %w", keyOTelResourceAttributes, entry, err))
			continue
		}

		attributes[key] = decoded
	}

	return attributes, errors.Join(errs...)
}

// validEndpoint reports whether value is an http or https URL with a host, as the OTLP exporters
// expect, such as http://10.0.0.1:4317.
func validEndpoint(value string) bool {
	u, err := url.Parse(value)

	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// splitList splits a comma-separated value and drops empty entries.
func splitList(value string) []string {
	var items []string

	for item := range strings.SplitSeq(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}

	return items
}

// trimmed returns the value of key without surrounding spaces.
func trimmed(v *viper.Viper, key string) string {
	return strings.TrimSpace(v.GetString(key))
}

// first returns the first value that is not empty.
func first(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}

	return ""
}
