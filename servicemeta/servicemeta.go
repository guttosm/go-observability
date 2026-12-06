// Package servicemeta describes the running service the way every telemetry signal must name it:
// the Datadog unified service tags (service, env, version) plus the git commit that built it.
//
// Logs, traces and metrics all take their identity from one Info, so the three are always tagged
// the same way and Datadog can link them, and link them to deployments.
package servicemeta

import (
	"os"
	"strings"
)

// Environment variables read by FromEnv. The DD_* names are the ones the Datadog Agent, the
// admission controller and the helm-charts go-service chart set; the OTEL_* names are the
// OpenTelemetry equivalents, used when the DD_* ones are absent.
const (
	EnvService       = "DD_SERVICE"
	EnvEnv           = "DD_ENV"
	EnvVersion       = "DD_VERSION"
	EnvCommitSHA     = "DD_GIT_COMMIT_SHA"
	EnvRepositoryURL = "DD_GIT_REPOSITORY_URL"
	EnvOTelService   = "OTEL_SERVICE_NAME"
)

// Info identifies a running service.
//
// Fields:
//   - Name (string): The service name, the `service` tag. Never empty after FromEnv.
//   - Env (string): The deployment environment, the `env` tag, such as production or local.
//   - Version (string): The version deployed, the `version` tag, such as sha-1a2b3c4 or 1.4.0.
//   - CommitSHA (string): The full git commit the binary was built from, for Datadog source code links.
//   - RepositoryURL (string): The git repository of the source, such as github.com/org/repo.
type Info struct {
	Name          string
	Env           string
	Version       string
	CommitSHA     string
	RepositoryURL string
}

// FromEnv reads the service identity from the environment.
//
// Parameters:
//   - defaultName (string): The name used when neither DD_SERVICE nor OTEL_SERVICE_NAME is set,
//     usually the name compiled into the binary.
//
// Returns:
//   - Info: The identity. Env and Version are empty when the environment does not set them.
func FromEnv(defaultName string) Info {
	return FromLookup(os.Getenv, defaultName)
}

// Lookup returns the value of an environment variable, or an empty string. os.Getenv is one.
type Lookup func(key string) string

// FromLookup is FromEnv reading the variables through lookup, so tests and callers with their
// own configuration source need no process environment.
func FromLookup(lookup Lookup, defaultName string) Info {
	return Info{
		Name:          first(lookup(EnvService), lookup(EnvOTelService), defaultName),
		Env:           strings.TrimSpace(lookup(EnvEnv)),
		Version:       strings.TrimSpace(lookup(EnvVersion)),
		CommitSHA:     strings.TrimSpace(lookup(EnvCommitSHA)),
		RepositoryURL: strings.TrimSpace(lookup(EnvRepositoryURL)),
	}
}

// first returns the first value that is not blank, trimmed.
func first(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}

	return ""
}
