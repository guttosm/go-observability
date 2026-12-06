package servicemeta_test

import (
	"testing"

	"github.com/guttosm/go-observability/servicemeta"
	"github.com/stretchr/testify/assert"
)

func TestFromLookup(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		env         map[string]string
		defaultName string
		want        servicemeta.Info
	}{
		{
			name: "datadog variables win and are trimmed",
			env: map[string]string{
				servicemeta.EnvService: " ledger ", servicemeta.EnvOTelService: "otel-name",
				servicemeta.EnvEnv: "production", servicemeta.EnvVersion: "sha-abc1234",
				servicemeta.EnvCommitSHA: "abc1234def", servicemeta.EnvRepositoryURL: "github.com/guttosm/app",
			},
			defaultName: "fallback",
			want:        servicemeta.Info{Name: "ledger", Env: "production", Version: "sha-abc1234", CommitSHA: "abc1234def", RepositoryURL: "github.com/guttosm/app"},
		},
		{
			name:        "otel service name when DD_SERVICE is blank",
			env:         map[string]string{servicemeta.EnvService: "  ", servicemeta.EnvOTelService: "otel-name"},
			defaultName: "fallback",
			want:        servicemeta.Info{Name: "otel-name"},
		},
		{
			name:        "default name when nothing is set",
			env:         map[string]string{},
			defaultName: "fallback",
			want:        servicemeta.Info{Name: "fallback"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := servicemeta.FromLookup(func(key string) string { return tt.env[key] }, tt.defaultName)

			assert.Equal(t, tt.want, got)
		})
	}
}
