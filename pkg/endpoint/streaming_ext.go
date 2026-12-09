// HariKube fork-owned file: Kafka streaming startup, CRD registration hooks and
// request-size plumbing for the endpoint package. Keeps endpoint.go upstream-pure.
package endpoint

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/k3s-io/kine/pkg/metrics"
	"github.com/k3s-io/kine/pkg/selectors"
	"github.com/k3s-io/kine/pkg/server"
	"github.com/k3s-io/kine/pkg/streams"
	streamdrivers "github.com/k3s-io/kine/pkg/streams/drivers"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/sirupsen/logrus"
	"go.etcd.io/etcd/server/v3/embed"
)

// loadKafkaIngressConfig loads the inbound (consumer) stream configuration.
// KAFKA_INGRESS_FILE must point at a YAML/JSON config file. Returns nil when
// ingress is disabled.
func loadKafkaIngressConfig() (*streams.ConsumerConfig, error) {
	if path := strings.TrimSpace(os.Getenv("KAFKA_INGRESS_FILE")); path != "" {
		return streams.LoadConsumerConfigFile(path)
	}
	return nil, nil
}

// loadKafkaEgressConfig loads the outbound (producer) stream configuration.
// KAFKA_EGRESS_FILE must point at a YAML/JSON config file. Returns nil when
// egress is disabled.
func loadKafkaEgressConfig() (*streams.ProducerConfig, error) {
	if path := strings.TrimSpace(os.Getenv("KAFKA_EGRESS_FILE")); path != "" {
		return streams.LoadProducerConfigFile(path)
	}
	return nil, nil
}

// registerKafkaMetrics registers the Kafka stream collectors.
func registerKafkaMetrics(r prometheus.Registerer) {
	r.MustRegister(
		metrics.KafkaConsumeTotal,
		metrics.KafkaConsumeTime,
		metrics.KafkaProduceTotal,
		metrics.KafkaProduceTime,
		metrics.KafkaProduceRetriesTotal,
	)
}

// startKafkaStreams starts the Kafka ingress consumer and egress producer when
// configured via KAFKA_INGRESS_FILE / KAFKA_EGRESS_FILE.
func startKafkaStreams(ctx context.Context, wg *sync.WaitGroup, backend server.Backend, config Config) error {
	if ingressConfig, err := loadKafkaIngressConfig(); err != nil {
		return fmt.Errorf("loading Kafka ingress configuration: %w", err)
	} else if ingressConfig != nil {
		if err := streams.StartKafkaConsumer(ctx, wg, backend, ingressConfig, config.KubernetesAPIEndpoint, config.KubernetesAPIValidationPoolSize); err != nil {
			return fmt.Errorf("creating Kafka consumer: %w", err)
		}
	}
	if egressConfig, err := loadKafkaEgressConfig(); err != nil {
		return fmt.Errorf("loading Kafka egress configuration: %w", err)
	} else if egressConfig != nil {
		kafkaProducer, err := streams.NewKafkaProducer(ctx, egressConfig)
		if err != nil {
			return fmt.Errorf("creating Kafka producer: %w", err)
		}
		streamdrivers.RegisterProducer("all", kafkaProducer)

		// Graceful shutdown: on signal-context cancellation, close the writer
		// so buffered batches flush before process exit. run() waits on wg.
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-ctx.Done()
			if err := kafkaProducer.Close(); err != nil {
				logrus.Errorf("Failed to close Kafka egress producer: %v", err)
			}
		}()
	}
	return nil
}

// maxRecvBytes returns the gRPC max receive size honoring Config.MaxRequestBytes.
func maxRecvBytes(config Config) int {
	maxRequestBytes := embed.DefaultMaxRequestBytes
	if config.MaxRequestBytes > 0 {
		maxRequestBytes = float64(config.MaxRequestBytes)
	}
	return int(maxRequestBytes) + grpcOverheadBytes
}

// wrapCRDHooks routes Create/Update through selectors.Wrap (for CRD
// registration hooks) and List/Count/Watch selector calls through the same
// Wrapper, which delegates to the backend's native SelectorBackend
// implementation when present and falls back to in-memory filtering
// otherwise. Bare List/Count/Watch keep hitting the backend directly.
func wrapCRDHooks(backend server.Backend) server.Backend {
	return crdHooks{Backend: backend, w: selectors.Wrap(backend)}
}

// crdHooks exposes the Create/Update hooks of selectors.Wrapper and forwards
// selector push-down to it. The pass-throughs are required: crdHooks embeds
// server.Backend, so without them it would not satisfy server.SelectorBackend
// and pkg/server would silently drop label/field selectors even when the
// wrapped backend supports them.
type crdHooks struct {
	server.Backend
	w *selectors.Wrapper
}

var _ server.SelectorBackend = crdHooks{}

func (c crdHooks) Create(ctx context.Context, key string, value []byte, lease int64) (int64, error) {
	return c.w.Create(ctx, key, value, lease)
}

func (c crdHooks) Update(ctx context.Context, key string, value []byte, revision, lease int64) (int64, *server.KeyValue, bool, error) {
	return c.w.Update(ctx, key, value, revision, lease)
}

func (c crdHooks) ListSelector(ctx context.Context, key, end string, limit, revision int64, keysOnly bool, labelSelector, fieldSelector string) (int64, []*server.KeyValue, error) {
	return c.w.ListSelector(ctx, key, end, limit, revision, keysOnly, labelSelector, fieldSelector)
}

func (c crdHooks) CountSelector(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) (int64, int64, error) {
	return c.w.CountSelector(ctx, key, end, revision, labelSelector, fieldSelector)
}

func (c crdHooks) WatchSelector(ctx context.Context, key, end string, revision int64, labelSelector, fieldSelector string) server.WatchResult {
	return c.w.WatchSelector(ctx, key, end, revision, labelSelector, fieldSelector)
}
