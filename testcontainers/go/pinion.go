// SPDX-License-Identifier: MIT OR Apache-2.0

// Package pinion is a testcontainers-go module for Pinion, the S3-compatible,
// MinIO-compatible object storage server.
//
//	ctr, err := pinion.Run(ctx, pinion.DefaultImage, pinion.WithBuckets("artifacts"))
//	defer testcontainers.TerminateContainer(ctr)
//	endpoint, _ := ctr.S3URL(ctx) // http://127.0.0.1:NNNNN
//
// It lives in its own Go module so the Pinion server keeps no third-party
// dependencies.
package pinion

import (
	"context"
	"fmt"
	"strings"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	// DefaultImage is the published Pinion image.
	DefaultImage = "ghcr.io/paps-jp/pinion:v1.0.0-rc.13"
	// DefaultUser and DefaultPassword are the root credentials used unless
	// WithUsername / WithPassword override them.
	DefaultUser     = "pinionadmin"
	DefaultPassword = "pinionadmin"

	s3Port      = "9000/tcp"
	consolePort = "9001/tcp"
)

// Container is a running Pinion server.
type Container struct {
	*testcontainers.DockerContainer
	Username string
	Password string
}

// WithUsername sets the root user (at least 3 characters).
func WithUsername(user string) testcontainers.CustomizeRequestOption {
	return testcontainers.WithEnv(map[string]string{"PINION_ROOT_USER": user})
}

// WithPassword sets the root password (at least 8 characters).
func WithPassword(password string) testcontainers.CustomizeRequestOption {
	return testcontainers.WithEnv(map[string]string{"PINION_ROOT_PASSWORD": password})
}

// WithBuckets creates buckets when the server starts.
func WithBuckets(buckets ...string) testcontainers.CustomizeRequestOption {
	return testcontainers.WithEnv(map[string]string{"PINION_BUCKETS": strings.Join(buckets, ",")})
}

// WithTrashDefault enables the trash (e.g. "7d") on every new bucket.
func WithTrashDefault(days string) testcontainers.CustomizeRequestOption {
	return testcontainers.WithEnv(map[string]string{"PINION_TRASH_DEFAULT": days})
}

// WithConsole also exposes the web console on port 9001.
func WithConsole() testcontainers.CustomizeRequestOption {
	return testcontainers.WithExposedPorts(consolePort)
}

// Run starts a Pinion container. The server stores data inside the
// container and is ready when /minio/health/ready answers.
func Run(ctx context.Context, img string, opts ...testcontainers.ContainerCustomizer) (*Container, error) {
	base := []testcontainers.ContainerCustomizer{
		testcontainers.WithEnv(map[string]string{
			"PINION_ROOT_USER":     DefaultUser,
			"PINION_ROOT_PASSWORD": DefaultPassword,
			"PINION_FSYNC":         "0",
		}),
		testcontainers.WithExposedPorts(s3Port),
		testcontainers.WithCmd("server", "/data", "--no-alias"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/minio/health/ready").WithPort(s3Port)),
	}
	ctr, err := testcontainers.Run(ctx, img, append(base, opts...)...)
	var c *Container
	if ctr != nil {
		c = &Container{DockerContainer: ctr, Username: DefaultUser, Password: DefaultPassword}
	}
	if err != nil {
		return c, fmt.Errorf("run pinion: %w", err)
	}
	info, err := ctr.Inspect(ctx)
	if err != nil {
		return c, fmt.Errorf("inspect pinion: %w", err)
	}
	for _, kv := range info.Config.Env {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "PINION_ROOT_USER":
			c.Username = v
		case "PINION_ROOT_PASSWORD":
			c.Password = v
		}
	}
	return c, nil
}

// ConnectionString returns host:port of the S3 API (the form minio-go's
// New expects).
func (c *Container) ConnectionString(ctx context.Context) (string, error) {
	return c.PortEndpoint(ctx, s3Port, "")
}

// S3URL returns the S3 API URL (http://host:port), suitable for
// AWS_ENDPOINT_URL or a `pinion alias set`.
func (c *Container) S3URL(ctx context.Context) (string, error) {
	return c.PortEndpoint(ctx, s3Port, "http")
}

// ConsoleURL returns the web console URL; the container must have been
// started WithConsole.
func (c *Container) ConsoleURL(ctx context.Context) (string, error) {
	return c.PortEndpoint(ctx, consolePort, "http")
}
