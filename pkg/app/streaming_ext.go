// HariKube fork-owned file: fork CLI flags (Kubernetes API dry-run gate for
// Kafka ingress, max request size). Keeps app.go upstream-pure.
package app

import "github.com/urfave/cli/v2"

// forkFlags returns the HariKube-specific CLI flags bound to the endpoint config.
func forkFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:        "kubernetes-api-endpoint",
			Usage:       "Kubernetes API server endpoint used by components (e.g., Kafka ingress dry-run gate).",
			Destination: &config.KubernetesAPIEndpoint,
			EnvVars:     []string{"KINE_KUBERNETES_API_ENDPOINT"},
		},
		&cli.IntFlag{
			Name:        "kubernetes-api-validation-pool-size",
			Usage:       "Size of the Kubernetes API dry-run validation pool used by Kafka ingress processing.",
			Destination: &config.KubernetesAPIValidationPoolSize,
			Value:       10,
			EnvVars:     []string{"KINE_KUBERNETES_API_VALIDATION_POOL_SIZE"},
		},
		&cli.Int64Flag{
			Name:        "max-request-bytes",
			Usage:       "Maximum etcd request size in bytes accepted by the gRPC server. Default is 16777216 (16 MiB).",
			Destination: &config.MaxRequestBytes,
			Value:       16 * 1024 * 1024,
			EnvVars:     []string{"KINE_MAX_REQUEST_BYTES"},
		},
	}
}
