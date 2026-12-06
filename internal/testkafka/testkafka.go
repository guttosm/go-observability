// Package testkafka starts the official Apache Kafka image for integration tests, in the version
// production runs on MSK.
//
// The testcontainers Kafka module only supports the Confluent images, so this starts
// apache/kafka itself: a single KRaft node that advertises the host port Docker mapped. That port
// is only known once the container runs, so the container waits for a starter script that is
// written after the port is known.
package testkafka

import (
	"context"
	"fmt"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	// Image is the broker version MSK runs in production (aws-infra kafka module, 3.9.x).
	Image = "apache/kafka:3.9.1"

	port          = "9094/tcp"
	starterScript = "/tmp/testcontainers_start.sh"
)

// Start runs a single-node broker that creates topics on first use.
//
// Returns:
//   - testcontainers.Container: The container, for the caller to terminate. Not nil when the start failed halfway.
//   - string: The bootstrap broker, host:port.
//   - error: When the broker did not start.
func Start(ctx context.Context) (testcontainers.Container, string, error) {
	var broker string

	container, err := testcontainers.Run(ctx, Image,
		testcontainers.WithExposedPorts(port),
		testcontainers.WithEnv(map[string]string{
			"KAFKA_NODE_ID":                                  "1",
			"KAFKA_PROCESS_ROLES":                            "broker,controller",
			"KAFKA_LISTENERS":                                "INTERNAL://:9092,EXTERNAL://:9094,CONTROLLER://:9093",
			"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP":           "INTERNAL:PLAINTEXT,EXTERNAL:PLAINTEXT,CONTROLLER:PLAINTEXT",
			"KAFKA_INTER_BROKER_LISTENER_NAME":               "INTERNAL",
			"KAFKA_CONTROLLER_LISTENER_NAMES":                "CONTROLLER",
			"KAFKA_CONTROLLER_QUORUM_VOTERS":                 "1@localhost:9093",
			"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR":         "1",
			"KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR": "1",
			"KAFKA_TRANSACTION_STATE_LOG_MIN_ISR":            "1",
			"KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS":         "0",
			"KAFKA_AUTO_CREATE_TOPICS_ENABLE":                "true",
		}),
		testcontainers.WithEntrypoint("sh"),
		testcontainers.WithCmd("-c", "while [ ! -f "+starterScript+" ]; do sleep 0.1; done; sh "+starterScript),
		testcontainers.WithLifecycleHooks(testcontainers.ContainerLifecycleHooks{
			PostStarts: []testcontainers.ContainerHook{
				func(ctx context.Context, c testcontainers.Container) error {
					if err := wait.ForMappedPort(port).WaitUntilReady(ctx, c); err != nil {
						return fmt.Errorf("wait for the mapped port: %w", err)
					}

					endpoint, err := c.PortEndpoint(ctx, port, "")
					if err != nil {
						return fmt.Errorf("port endpoint: %w", err)
					}

					broker = endpoint

					script := fmt.Sprintf("export KAFKA_ADVERTISED_LISTENERS=INTERNAL://localhost:9092,EXTERNAL://%s\nexec /etc/kafka/docker/run\n", endpoint)
					if err := c.CopyToContainer(ctx, []byte(script), starterScript, 0o755); err != nil {
						return fmt.Errorf("copy the starter script: %w", err)
					}

					return wait.ForLog("Kafka Server started").WithStartupTimeout(2*time.Minute).WaitUntilReady(ctx, c)
				},
			},
		}),
	)

	return container, broker, err
}
