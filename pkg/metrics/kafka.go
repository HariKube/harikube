package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/sirupsen/logrus"
)

// Kafka stream (inbound/outbound) metrics. All series carry a "topic" label
// so multi-topic deployments can be split per stream.
var (
	// KafkaConsumeTotal counts messages fetched by the inbound (ingress) consumer.
	// result: success | invalid_key | dry_run_failed | backend_error | commit_error | decode_error
	KafkaConsumeTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kine_kafka_consume_total",
		Help: "Total number of messages consumed from the inbound Kafka stream",
	}, []string{"topic", "operation", "result"})

	// KafkaConsumeTime observes end-to-end processing time per consumed message
	// (fetch -> validation -> backend op -> commit).
	KafkaConsumeTime = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "kine_kafka_consume_seconds",
		Help:    "Length of time to process one inbound Kafka message",
		Buckets: prometheus.ExponentialBuckets(0.001, 2, 14),
	}, []string{"topic", "operation", "result"})

	// KafkaProduceTotal counts messages sent on the outbound (egress) stream,
	// including DLQ writes. stream: egress | dlq. result: success | error.
	KafkaProduceTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kine_kafka_produce_total",
		Help: "Total number of messages produced to outbound Kafka streams",
	}, []string{"stream", "topic", "result"})

	// KafkaProduceTime observes time per produce call, including retries.
	KafkaProduceTime = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "kine_kafka_produce_seconds",
		Help:    "Length of time per outbound Kafka produce call (including retries)",
		Buckets: prometheus.ExponentialBuckets(0.001, 2, 14),
	}, []string{"stream", "topic", "result"})

	// KafkaProduceRetriesTotal counts application-level write retry attempts
	// (on top of kafka-go MaxAttempts).
	KafkaProduceRetriesTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kine_kafka_produce_retries_total",
		Help: "Total number of application-level Kafka write retry attempts",
	}, []string{"stream", "topic"})
)

var (
	// SlowKafkaConsumeThreshold: consumed messages processed slower than this are logged.
	SlowKafkaConsumeThreshold = 5 * time.Second
	// SlowKafkaProduceThreshold: produce calls slower than this are logged.
	SlowKafkaProduceThreshold = 5 * time.Second
)

// ObserveKafkaConsume records one consumed inbound message and logs slow processing.
func ObserveKafkaConsume(topic, operation, result string, start time.Time, fields logrus.Fields) {
	duration := time.Since(start)
	KafkaConsumeTotal.WithLabelValues(topic, operation, result).Inc()
	KafkaConsumeTime.WithLabelValues(topic, operation, result).Observe(duration.Seconds())
	if SlowKafkaConsumeThreshold > 0 && duration >= SlowKafkaConsumeThreshold {
		entry := logrus.WithFields(fields)
		entry = entry.WithFields(logrus.Fields{
			"direction": "inbound",
			"topic":     topic,
			"operation": operation,
			"result":    result,
			"duration":  duration.String(),
		})
		if result == ResultSuccess {
			entry.Warnf("Slow Kafka consume")
		} else {
			entry.Warnf("Slow Kafka consume (failed)")
		}
	}
}

// ObserveKafkaProduce records one outbound produce call and logs slow writes.
func ObserveKafkaProduce(stream, topic, result string, start time.Time, attempts int, fields logrus.Fields) {
	duration := time.Since(start)
	KafkaProduceTotal.WithLabelValues(stream, topic, result).Inc()
	KafkaProduceTime.WithLabelValues(stream, topic, result).Observe(duration.Seconds())
	if attempts > 1 {
		KafkaProduceRetriesTotal.WithLabelValues(stream, topic).Add(float64(attempts - 1))
	}
	if SlowKafkaProduceThreshold > 0 && duration >= SlowKafkaProduceThreshold {
		entry := logrus.WithFields(fields)
		entry = entry.WithFields(logrus.Fields{
			"direction": "outbound",
			"stream":    stream,
			"topic":     topic,
			"result":    result,
			"attempts":  attempts,
			"duration":  duration.String(),
		})
		entry.Warnf("Slow Kafka produce")
	}
}
