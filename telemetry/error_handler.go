package telemetry

import "log/slog"

// logWarning is the default error handler: export errors are logged, never fatal.
func logWarning(err error) {
	slog.Warn("OpenTelemetry export failed", "error", err.Error())
}
