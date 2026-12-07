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

				brokers := fmt.Sprintf("%v", config.Brokers)
				logrus.Infof("Worker %s subscribed to topic: %s [reader:%d]", brokers, config.Topic, idx)

				// bounded worker pool controls in-flight validation concurrency
				poolSize := validationPoolSize
				if poolSize <= 0 {
					poolSize = 1
				}
				sem := make(chan struct{}, poolSize)
				var workerWG2 sync.WaitGroup
				fatal := make(chan struct{}, 1)

				// shared per-message processing closure to avoid duplication; returns true if outer loop should break
				handleMessage := func(mm kafka.Message, async bool) bool {
					key := string(mm.Key)
					keyParts := strings.Split(key, "#")
					if len(keyParts) != 2 {
						logrus.Errorf("Worker %s received invalid key for %s: %v", brokers, key, errors.New("invalid topic format"))

						if dlqWriter != nil {
							br := false
							dlqWriter.SendMessage(key, mm.Value,
								func(dlqErr error) {
									logrus.Errorf("Worker %s failed to write to DLQ [Key: %s]: %v. Skipping offset commit.", brokers, key, dlqErr)
									br = true
								},
								map[string][]byte{"x-error-reason": []byte(fmt.Sprintf("invalid key format: %s", key))},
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
						}

						commCtx, commCancel := context.WithTimeout(ctx, commitTimeout)
						if err := r.CommitMessages(commCtx, mm); err != nil {
							logrus.Errorf("Worker %s error committing message [%s]: %v", brokers, key, err)
							commCancel()
							return true
						}
						commCancel()
						return false
					}

					var backendErr error
					opCtx, opCancel := context.WithTimeout(ctx, backendOpTimeout)
					defer opCancel()

					// Perform Kubernetes dry-run validation before trying backend mutations
					if err := func() error {
						kubeCtx, kubeCancel := context.WithTimeout(ctx, dryRunTimeout)
						defer kubeCancel()
						return performKubernetesDryRun(kubeCtx, kubernetesAPIEndpoint, keyParts[0], keyParts[1], mm.Value)
					}(); err != nil {
						// Send to DLQ and commit
						logrus.Errorf("Worker %s dry-run validation failed for [%s]: %v", brokers, key, err)
						if dlqWriter != nil {
							br := false
							dlqWriter.SendMessage(key, mm.Value,
								func(dlqErr error) {
									logrus.Errorf("Worker %s failed to write to DLQ [Key: %s]: %v. Skipping offset commit.", brokers, key, dlqErr)
									br = true
								},
								map[string][]byte{"x-error-reason": []byte(err.Error())},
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
						}

						commCtx, commCancel := context.WithTimeout(ctx, commitTimeout)
						if err := r.CommitMessages(commCtx, mm); err != nil {
							logrus.Errorf("Worker %s error committing message [%s]: %v", brokers, key, err)
							commCancel()
							return true
						}
						commCancel()
						return false
					}
					switch keyParts[1] {
					case "create":
						obj := &unstructured.Unstructured{}
						if _, _, backendErr = unstructuredDecoder.Decode(mm.Value, nil, obj); backendErr != nil {
							logrus.Errorf("Worker %s failed to decode object [%s]: %v", brokers, key, backendErr)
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
							logrus.Errorf("Worker %s failed to default new object [%s]: %v", brokers, key, backendErr)
							return false
						}
						if _, backendErr = backend.Create(opCtx, keyParts[0], objNewValue, 0); backendErr != nil {
							logrus.Errorf("Worker %s failed to create object [%s]: %v", brokers, key, backendErr)
						}
					case "update":
						obj := util.GetObjectByKey(keyParts[0])
						if _, _, backendErr = decoder.Decode(mm.Value, nil, obj); backendErr != nil {
							logrus.Errorf("Worker %s failed to decode object [%s]: %v", brokers, key, backendErr)
							return false
						}
						var revision int64
						resourceVersion := util.GetResourceVersionByObject(obj)
						revision, backendErr = strconv.ParseInt(resourceVersion, 10, 64)
						if backendErr != nil {
							logrus.Errorf("Worker %s failed to parse resource version %s of [%s]: %v", brokers, resourceVersion, key, backendErr)
							return false
						}
						if _, _, _, backendErr = backend.Update(opCtx, keyParts[0], mm.Value, revision, 0); backendErr != nil {
							logrus.Errorf("Worker %s failed to update object [%s]: %v", brokers, key, backendErr)
						}
					case "delete":
						if _, _, _, backendErr = backend.Delete(opCtx, keyParts[0], 0); backendErr != nil {
							logrus.Errorf("Worker %s failed to delete object [%s]: %v", brokers, key, backendErr)
						}
					default:
						backendErr = fmt.Errorf("Worker %s unsupported operation: %s", brokers, keyParts[1])
					}

					commCtx, commCancel := context.WithTimeout(ctx, commitTimeout)

					if backendErr != nil && dlqWriter != nil {
						br := false
						dlqWriter.SendMessage(key, mm.Value,
							func(dlqErr error) {
								logrus.Errorf("Worker %s failed to write to DLQ [Key: %s]: %v. Skipping offset commit.", brokers, key, dlqErr)
								br = true
							},
							map[string][]byte{"x-error-reason": []byte(backendErr.Error())},
						)
						if br {
							commCancel()
							if async {
								select {
								case fatal <- struct{}{}:
								default:
								}
								_ = r.Close()
							}
							return true
						}
					}
					if err := r.CommitMessages(commCtx, mm); err != nil {
						logrus.Errorf("Worker %s error committing message [%s]: %v", brokers, key, err)
						commCancel()
						return true
					}
					commCancel()
					return false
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

						logrus.Errorf("Worker %s failed to fetch message: %v", brokers, err)

						continue
					}

					logrus.Debugf("Worker %s: topic=%s partition=%d offset=%d key=%s",
						brokers, m.Topic, m.Partition, m.Offset, string(m.Key))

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
					logrus.Errorf("Worker %s failed to close reader: %v", brokers, err)
				}

				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
					logrus.Infof("Worker %s cooldown finished: %s", brokers, config.Topic)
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

	err := p.writeWithRetry(&msg)
	if err != nil {
		logrus.Errorf("Failed to write message to Kafka %s (key: %s): %v", p.name, key, err)

		if errorCallback != nil {
			errorCallback(err)
		} else if p.dlqWriter != nil {
			p.dlqWriter.SendMessage(key, value,
				func(dlqErr error) {
					logrus.Errorf("Worker %s failed to write to DLQ [Key: %s]: %v. Skipping offset commit.", p.name, key, dlqErr)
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
func (p *KafkaProducer) writeWithRetry(msg *kafka.Message) error {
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
			return nil
		}
		if p.ctx.Err() != nil {
			return err
		}
		if i < attempts-1 {
			logrus.Warnf("Kafka write attempt %d/%d to %s failed (key: %s): %v; retrying in %s", i+1, attempts, p.name, string(msg.Key), err, backoff)
			select {
			case <-p.ctx.Done():
				return err
			case <-time.After(backoff):
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
	return err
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
