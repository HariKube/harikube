package streams

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	jsoniter "github.com/json-iterator/go"
	"github.com/k3s-io/kine/pkg/metrics"
	"github.com/k3s-io/kine/pkg/server"
	"github.com/k3s-io/kine/pkg/util"
	"github.com/segmentio/kafka-go"
	"github.com/segmentio/kafka-go/compress"
	"github.com/sirupsen/logrus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured/unstructuredscheme"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	kjson "k8s.io/apimachinery/pkg/runtime/serializer/json"
	"k8s.io/apimachinery/pkg/types"
)

var (
	decoder = serializer.NewCodecFactory(runtime.NewScheme()).UniversalDeserializer()

	unstructuredDecoder = kjson.NewSerializerWithOptions(
		kjson.DefaultMetaFactory,
		unstructuredscheme.NewUnstructuredCreator(),
		unstructuredscheme.NewUnstructuredObjectTyper(),
		kjson.SerializerOptions{Yaml: true, Pretty: false, Strict: false},
	)
)

// StartKafkaConsumer starts the inbound (ingress) Kafka stream from a
// validated ConsumerConfig. It spawns config.Readers concurrent reader
// goroutines and returns immediately; the readers run until ctx is cancelled.
func StartKafkaConsumer(ctx context.Context, wg *sync.WaitGroup, backend server.Backend, config *ConsumerConfig, kubernetesAPIEndpoint string, validationPoolSize int) error {
	var dlqWriter *KafkaProducer
	var err error
	if config.DLQ != nil {
		dlqWriter, err = NewKafkaProducer(ctx, config.DLQ)
		if err != nil {
			return fmt.Errorf("creating DLQ producer: %w", err)
		}
		dlqWriter.stream = "dlq"
	}

	readerCount := config.ReaderCount()

	// Close DLQ writer when the context is done (single close for shared writer)
	if dlqWriter != nil {
		go func() {
			<-ctx.Done()
			_ = dlqWriter.Close()
		}()
	}

	dialer, err := config.dialer()
	if err != nil {
		return err
	}

	dryRunTimeout := time.Duration(config.Timeouts.DryRun)
	backendOpTimeout := time.Duration(config.Timeouts.BackendOp)
	commitTimeout := time.Duration(config.Timeouts.Commit)

	for i := 0; i < readerCount; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()

			for {
				r := kafka.NewReader(kafka.ReaderConfig{
					Brokers:                config.Brokers,
					GroupID:                config.GroupID,
					GroupTopics:            config.GroupTopics,
					Topic:                  config.Topic,
					Partition:              config.Partition,
					QueueCapacity:          config.QueueCapacity,
					MinBytes:               config.MinBytes,
					MaxBytes:               config.MaxBytes,
					MaxWait:                time.Duration(config.MaxWait),
					ReadBatchTimeout:       time.Duration(config.ReadBatchTimeout),
					ReadLagInterval:        time.Duration(config.ReadLagInterval),
					HeartbeatInterval:      time.Duration(config.HeartbeatInterval),
					CommitInterval:         time.Duration(config.CommitInterval),
					PartitionWatchInterval: time.Duration(config.PartitionWatchInterval),
					WatchPartitionChanges:  config.WatchPartitionChanges,
					SessionTimeout:         time.Duration(config.SessionTimeout),
					RebalanceTimeout:       time.Duration(config.RebalanceTimeout),
					JoinGroupBackoff:       time.Duration(config.JoinGroupBackoff),
					RetentionTime:          time.Duration(config.RetentionTime),
					StartOffset:            config.StartOffset,
					ReadBackoffMin:         time.Duration(config.ReadBackoffMin),
					ReadBackoffMax:         time.Duration(config.ReadBackoffMax),
					MaxAttempts:            config.MaxAttempts,
					OffsetOutOfRangeError:  config.OffsetOutOfRangeError,
					Dialer:                 dialer,
				})

				workerLog := logrus.WithFields(logrus.Fields{
					"direction": "inbound",
					"brokers":   fmt.Sprintf("%v", config.Brokers),
					"group_id":  config.GroupID,
					"topic":     config.Topic,
					"reader":    idx,
				})
				workerLog.Infof("Kafka consumer subscribed")

				// bounded worker pool controls in-flight validation concurrency
				poolSize := validationPoolSize
				if poolSize <= 0 {
					poolSize = 1
				}
				sem := make(chan struct{}, poolSize)
				var workerWG2 sync.WaitGroup
				fatal := make(chan struct{}, 1)

				// sendToDLQ writes the message to the DLQ; on DLQ write failure it
				// reports fatal (closing the reader when async) and returns true.
				sendToDLQ := func(msgLog *logrus.Entry, mm kafka.Message, reason string, async bool) bool {
					if dlqWriter == nil {
						return false
					}
					br := false
					dlqWriter.SendMessage(string(mm.Key), mm.Value,
						func(dlqErr error) {
							msgLog.WithError(dlqErr).Errorf("Failed to write message to DLQ; skipping offset commit")
							br = true
						},
						map[string][]byte{"x-error-reason": []byte(reason)},
					)
					if br {
						if async {
							select {
							case fatal <- struct{}{}:
							default:
							}
							_ = r.Close()
						}
						return true
					}
					return false
				}

				// commit commits the message offset; returns true if the outer loop should break.
				commit := func(msgLog *logrus.Entry, mm kafka.Message) bool {
					commCtx, commCancel := context.WithTimeout(ctx, commitTimeout)
					defer commCancel()
					if err := r.CommitMessages(commCtx, mm); err != nil {
						msgLog.WithError(err).Errorf("Failed to commit message offset")
						return true
					}
					return false
				}

				// shared per-message processing closure to avoid duplication; returns true if outer loop should break
				handleMessage := func(mm kafka.Message, async bool) bool {
					start := time.Now()
					key := string(mm.Key)
					msgLog := workerLog.WithFields(logrus.Fields{
						"topic":     mm.Topic,
						"partition": mm.Partition,
						"offset":    mm.Offset,
						"key":       key,
					})
					msgLog.Debugf("Fetched message")

					// observe records metrics and slow-processing logs for this message.
					observe := func(operation, result string) {
						metrics.ObserveKafkaConsume(mm.Topic, operation, result, start, logrus.Fields{
							"partition": mm.Partition,
							"offset":    mm.Offset,
							"key":       key,
							"reader":    idx,
						})
					}

					keyParts := strings.Split(key, "#")
					if len(keyParts) != 2 {
						msgLog.WithError(errors.New("invalid key format")).Errorf("Message key must be <resource>#<operation>")
						observe("unknown", "invalid_key")

						if sendToDLQ(msgLog, mm, fmt.Sprintf("invalid key format: %s", key), async) {
							return true
						}
						return commit(msgLog, mm)
					}
					operation := keyParts[1]
					msgLog = msgLog.WithField("operation", operation)

					var backendErr error
					opCtx, opCancel := context.WithTimeout(ctx, backendOpTimeout)
					defer opCancel()

					// Perform Kubernetes dry-run validation before trying backend mutations
					dryRunStart := time.Now()
					if err := func() error {
						kubeCtx, kubeCancel := context.WithTimeout(ctx, dryRunTimeout)
						defer kubeCancel()
						return performKubernetesDryRun(kubeCtx, kubernetesAPIEndpoint, keyParts[0], operation, mm.Value)
					}(); err != nil {
						msgLog.WithError(err).WithField("dry_run_duration", time.Since(dryRunStart).String()).
							Errorf("Kubernetes dry-run validation failed")
						observe(operation, "dry_run_failed")

						if sendToDLQ(msgLog, mm, err.Error(), async) {
							return true
						}
						return commit(msgLog, mm)
					}
					dryRunDuration := time.Since(dryRunStart)

					backendStart := time.Now()
					switch operation {
					case "create":
						obj := &unstructured.Unstructured{}
						if _, _, backendErr = unstructuredDecoder.Decode(mm.Value, nil, obj); backendErr != nil {
							msgLog.WithError(backendErr).Errorf("Failed to decode object")
							observe(operation, "decode_error")
							return false
						}
						if obj.GetCreationTimestamp().Time.IsZero() {
							obj.SetCreationTimestamp(metav1.NewTime(time.Now()))
						}
						if obj.GetGeneration() == 0 {
							obj.SetGeneration(1)
						}
						if obj.GetUID() == "" {
							obj.SetUID(types.UID(uuid.New().String()))
						}
						// Only default namespace for namespaced resources; keep cluster-scoped resources (e.g. ClusterRole) namespace-empty
						if obj.GetNamespace() == "" {
							gvk := obj.GroupVersionKind()
							_, _, namespaced := util.GetResourceMappingByGVK(gvk)
							if namespaced {
								obj.SetNamespace("default")
							}
						}
						var objNewValue []byte
						objNewValue, backendErr = jsoniter.Marshal(obj)
						if backendErr != nil {
							msgLog.WithError(backendErr).Errorf("Failed to default new object")
							observe(operation, "decode_error")
							return false
						}
						if _, backendErr = backend.Create(opCtx, keyParts[0], objNewValue, 0); backendErr != nil {
							msgLog.WithError(backendErr).Errorf("Failed to create object in backend")
						}
					case "update":
						obj := util.GetObjectByKey(keyParts[0])
						if _, _, backendErr = decoder.Decode(mm.Value, nil, obj); backendErr != nil {
							msgLog.WithError(backendErr).Errorf("Failed to decode object")
							observe(operation, "decode_error")
							return false
						}
						var revision int64
						resourceVersion := util.GetResourceVersionByObject(obj)
						revision, backendErr = strconv.ParseInt(resourceVersion, 10, 64)
						if backendErr != nil {
							msgLog.WithError(backendErr).Errorf("Failed to parse resource version %q", resourceVersion)
							observe(operation, "decode_error")
							return false
						}
						if _, _, _, backendErr = backend.Update(opCtx, keyParts[0], mm.Value, revision, 0); backendErr != nil {
							msgLog.WithError(backendErr).Errorf("Failed to update object in backend")
						}
					case "delete":
						if _, _, _, backendErr = backend.Delete(opCtx, keyParts[0], 0); backendErr != nil {
							msgLog.WithError(backendErr).Errorf("Failed to delete object in backend")
						}
					default:
						backendErr = fmt.Errorf("unsupported operation: %s", operation)
						msgLog.WithError(backendErr).Errorf("Unsupported operation")
					}
					backendDuration := time.Since(backendStart)

					if backendErr != nil {
						observe(operation, "backend_error")
						if sendToDLQ(msgLog, mm, backendErr.Error(), async) {
							return true
						}
					} else {
						observe(operation, "success")
						msgLog.WithFields(logrus.Fields{
							"dry_run_duration": dryRunDuration.String(),
							"backend_duration": backendDuration.String(),
							"duration":         time.Since(start).String(),
						}).Debugf("Message processed")
					}

					return commit(msgLog, mm)
				}

				for {
					if ctx.Err() != nil {
						break
					}

					m, err := r.FetchMessage(ctx)
					if err != nil {
						if ctx.Err() != nil {
							break
						}

						workerLog.WithError(err).Errorf("Failed to fetch message")

						continue
					}

					// if configured for concurrency, dispatch message processing to worker pool
					if poolSize > 1 {
						sem <- struct{}{}
						workerWG2.Add(1)
						go func(mm kafka.Message) {
							defer func() { <-sem; workerWG2.Done() }()
							handleMessage(mm, true)
						}(m)
						// continue outer loop; original inline path will run only when pool size == 1
						continue
					}

					// synchronous processing for non-pooled path
					if handleMessage(m, false) {
						break
					}
					continue
				}

				// wait for any in-flight worker goroutines to finish
				workerWG2.Wait()

				if err := r.Close(); err != nil {
					workerLog.WithError(err).Errorf("Failed to close reader")
				}

				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
					workerLog.Infof("Cooldown finished; resubscribing")
				}
			}
		}()
	}

	return nil
}

type KafkaProducer struct {
	name      string
	ctx       context.Context
	writer    *kafka.Writer
	config    *ProducerConfig
	dlqWriter *KafkaProducer
	// stream labels the producer for metrics/logging: "egress" for the main
	// outbound stream, "dlq" for dead-letter writers.
	stream string
}

// NewKafkaProducer creates a producer for the outbound (egress) stream from a
// validated ProducerConfig. If config.DLQ is set, a DLQ producer is created
// recursively and failed messages are forwarded to it.
func NewKafkaProducer(ctx context.Context, config *ProducerConfig) (*KafkaProducer, error) {
	dialer, err := config.dialer()
	if err != nil {
		return nil, err
	}

	producer := KafkaProducer{
		name:   strings.Join(config.Brokers, ","),
		ctx:    ctx,
		config: config,
		stream: "egress",
		writer: kafka.NewWriter(kafka.WriterConfig{
			Brokers:     config.Brokers,
			Topic:       config.Topic,
			Balancer:    &kafka.LeastBytes{},
			MaxAttempts: config.MaxAttempts,

			BatchSize:        config.BatchSize,
			BatchBytes:       int(config.BatchBytes),
			BatchTimeout:     time.Duration(config.BatchTimeout),
			ReadTimeout:      time.Duration(config.ReadTimeout),
			WriteTimeout:     time.Duration(config.WriteTimeout),
			RequiredAcks:     config.RequiredAcks,
			Async:            config.Async,
			CompressionCodec: compressionCodec(config.Compression).Codec(),

			Dialer: dialer,
		}),
	}

	if config.DLQ != nil {
		producer.dlqWriter, err = NewKafkaProducer(ctx, config.DLQ)
		if err != nil {
			return nil, err
		}
		producer.dlqWriter.stream = "dlq"
	}

	return &producer, nil
}

// compressionCodec maps a compression name to the kafka-go codec; unknown or
// empty names fall back to no compression.
func compressionCodec(name string) compress.Compression {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "gzip":
		return compress.Gzip
	case "snappy":
		return compress.Snappy
	case "lz4":
		return compress.Lz4
	case "zstd":
		return compress.Zstd
	default:
		return 0
	}
}

// producerLog returns a logrus entry with the producer's identity fields.
func (p *KafkaProducer) producerLog(key string) *logrus.Entry {
	return logrus.WithFields(logrus.Fields{
		"direction": "outbound",
		"stream":    p.stream,
		"brokers":   p.name,
		"topic":     p.config.Topic,
		"key":       key,
	})
}

func (p *KafkaProducer) SendMessage(key string, value []byte, errorCallback func(error), headers map[string][]byte) {
	msg := kafka.Message{
		Key:   []byte(key),
		Value: value,
	}
	if len(headers) != 0 {
		msg.Headers = []kafka.Header{}
		for k, v := range headers {
			msg.Headers = append(msg.Headers, kafka.Header{
				Key:   k,
				Value: v,
			})
		}
	}

	start := time.Now()
	attempts, err := p.writeWithRetry(&msg)
	result := metrics.ResultSuccess
	if err != nil {
		result = metrics.ResultError
	}
	metrics.ObserveKafkaProduce(p.stream, p.config.Topic, result, start, attempts, logrus.Fields{
		"key":     key,
		"brokers": p.name,
	})

	if err != nil {
		p.producerLog(key).WithError(err).WithField("attempts", attempts).Errorf("Failed to write message to Kafka")

		if errorCallback != nil {
			errorCallback(err)
		} else if p.dlqWriter != nil {
			p.dlqWriter.SendMessage(key, value,
				func(dlqErr error) {
					p.producerLog(key).WithError(dlqErr).Errorf("Failed to write message to DLQ; skipping offset commit")
				},
				map[string][]byte{
					"x-error-reason": []byte(err.Error()),
				},
			)
		}
	}
}

// writeWithRetry writes a message with application-level retry and exponential
// backoff, on top of the per-attempt retries done by kafka-go (MaxAttempts).
// It returns the number of attempts performed and the last error, if any.
func (p *KafkaProducer) writeWithRetry(msg *kafka.Message) (int, error) {
	retry := p.config.Retry
	attempts := retry.MaxAttempts
	if attempts <= 0 {
		attempts = 1
	}
	backoff := time.Duration(retry.BackoffMin)
	if backoff <= 0 {
		backoff = 200 * time.Millisecond
	}
	maxBackoff := time.Duration(retry.BackoffMax)
	if maxBackoff <= 0 {
		maxBackoff = 10 * time.Second
	}

	timeout := time.Duration(p.config.WriteTimeout)
	if timeout <= 0 {
		timeout = 10 * time.Second
	}

	var err error
	for i := 0; i < attempts; i++ {
		ctx, cancel := context.WithTimeout(p.ctx, timeout)
		err = p.writer.WriteMessages(ctx, *msg)
		cancel()
		if err == nil {
			return i + 1, nil
		}
		if p.ctx.Err() != nil {
			return i + 1, err
		}
		if i < attempts-1 {
			p.producerLog(string(msg.Key)).WithError(err).WithFields(logrus.Fields{
				"attempt":     i + 1,
				"max_retries": attempts,
				"backoff":     backoff.String(),
			}).Warnf("Kafka write failed; retrying")
			select {
			case <-p.ctx.Done():
				return i + 1, err
			case <-time.After(backoff):
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
	return attempts, err
}

func (p *KafkaProducer) Close() error {
	if p == nil {
		return nil
	}
	var errs []error
	if p.writer != nil {
		errs = append(errs, p.writer.Close())
	}
	if p.dlqWriter != nil {
		errs = append(errs, p.dlqWriter.Close())
	}
	return errors.Join(errs...)
}
