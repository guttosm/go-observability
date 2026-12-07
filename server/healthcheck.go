package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"
)

// HealthcheckArg is the argument that makes the binary check the instance already running
// instead of starting one: distroless images have no shell, so it is their container healthcheck.
//
//	HEALTHCHECK CMD ["/service", "healthcheck"]
const HealthcheckArg = "healthcheck"

// healthcheckTimeout bounds the whole check.
const healthcheckTimeout = 3 * time.Second

// Healthcheck calls GET /readyz on the loopback interface and fails unless it answers 200.
//
// Parameters:
//   - ctx: bounds the call, together with a three-second timeout.
//   - port: the port the instance listens on, such as cfg.Server.Port.
//
// Returns:
//   - error: when the instance cannot be reached or does not answer 200.
func Healthcheck(ctx context.Context, port string) error {
	ctx, cancel := context.WithTimeout(ctx, healthcheckTimeout)
	defer cancel()

	url := "http://" + net.JoinHostPort("127.0.0.1", port) + "/readyz"

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("healthcheck request: %w", err)
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return fmt.Errorf("healthcheck: %w", err)
	}

	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck: %s answered %s", url, response.Status)
	}

	return nil
}
