package streams

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/segmentio/kafka-go"
	"github.com/segmentio/kafka-go/sasl/plain"
	"github.com/segmentio/kafka-go/sasl/scram"
	yaml "gopkg.in/yaml.v3"
)

// Duration is a time.Duration that unmarshals from either a duration string
// ("500ms", "10s", "1m") or an integer interpreted as milliseconds.
type Duration time.Duration

func (d *Duration) UnmarshalJSON(b []byte) error {
	var v interface{}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	return d.set(v)
}

func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var v interface{}
	if err := value.Decode(&v); err != nil {
		return err
	}
	return d.set(v)
}

func (d *Duration) set(v interface{}) error {
	switch t := v.(type) {
	case string:
		parsed, err := time.ParseDuration(t)
		if err != nil {
			return fmt.Errorf("invalid duration %q: %w", t, err)
		}
		*d = Duration(parsed)
		return nil
	case int:
		*d = Duration(time.Duration(t) * time.Millisecond)
		return nil
	case int64:
		*d = Duration(time.Duration(t) * time.Millisecond)
		return nil
	case float64:
		*d = Duration(time.Duration(t * float64(time.Millisecond)))
		return nil
	default:
		return fmt.Errorf("invalid duration type %T", v)
	}
}

// TLSConfig configures TLS for a Kafka connection.
type TLSConfig struct {
	CAFile             string `json:"ca_file" yaml:"ca_file"`
	CertFile           string `json:"cert_file" yaml:"cert_file"`
	KeyFile            string `json:"key_file" yaml:"key_file"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify" yaml:"insecure_skip_verify"`
}

// SASLConfig configures SASL authentication for a Kafka connection.
// The password should not be stored in the config file; use password_env or
// password_file so it can be sourced from a secret.
type SASLConfig struct {
	Mechanism    string `json:"mechanism" yaml:"mechanism"` // PLAIN | SCRAM-SHA-256 | SCRAM-SHA-512
	Username     string `json:"username" yaml:"username"`
	Password     string `json:"password" yaml:"password"` // discouraged; prefer password_env/password_file
	PasswordEnv  string `json:"password_env" yaml:"password_env"`
	PasswordFile string `json:"password_file" yaml:"password_file"`
}

// resolvePassword returns the SASL password from (in order): inline password,
// password_env, password_file.
func (s *SASLConfig) resolvePassword() (string, error) {
	if s.Password != "" {
		return s.Password, nil
	}
	if s.PasswordEnv != "" {
		if v, ok := os.LookupEnv(s.PasswordEnv); ok {
			return v, nil
		}
		return "", fmt.Errorf("sasl password_env %q is not set", s.PasswordEnv)
	}
	if s.PasswordFile != "" {
		b, err := os.ReadFile(s.PasswordFile)
		if err != nil {
			return "", fmt.Errorf("failed to read sasl password_file %q: %w", s.PasswordFile, err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return "", nil
}

// SecurityConfig configures the transport security of a Kafka connection.
type SecurityConfig struct {
	Protocol string     `json:"protocol" yaml:"protocol"` // PLAINTEXT | SSL | SASL_SSL | SASL_PLAINTEXT
	TLS      TLSConfig  `json:"tls" yaml:"tls"`
	SASL     SASLConfig `json:"sasl" yaml:"sasl"`
}

func (s *SecurityConfig) validate() error {
	proto := strings.ToUpper(strings.TrimSpace(s.Protocol))
	if proto == "" {
		return nil // defaults to PLAINTEXT (or legacy env-based dialer)
	}
	switch proto {
	case "PLAINTEXT", "SSL", "SASL_SSL", "SASL_PLAINTEXT":
	default:
		return fmt.Errorf("unsupported security protocol: %s", proto)
	}
	if proto == "SASL_SSL" || proto == "SASL_PLAINTEXT" {
		mech := strings.ToUpper(strings.TrimSpace(s.SASL.Mechanism))
		if mech == "" {
			mech = "PLAIN"
		}
		switch mech {
		case "PLAIN", "SCRAM-SHA-256", "SCRAM-SHA-512":
		default:
			return fmt.Errorf("unsupported sasl mechanism: %s", mech)
		}
		if s.SASL.Username == "" {
			return errors.New("sasl username is required")
		}
		if _, err := s.SASL.resolvePassword(); err != nil {
			return err
		}
	}
	return nil
}

// buildDialer builds a kafka.Dialer from this security config. TLS and SASL
// files/credentials are loaded eagerly; any error fails fast.
func (s *SecurityConfig) buildDialer() (*kafka.Dialer, error) {
	d := &kafka.Dialer{Timeout: 10 * time.Second}

	proto := strings.ToUpper(strings.TrimSpace(s.Protocol))
	if proto == "" || proto == "PLAINTEXT" {
		return d, nil
	}
	if proto != "SSL" && proto != "SASL_SSL" && proto != "SASL_PLAINTEXT" {
		return nil, fmt.Errorf("unsupported security protocol: %s", proto)
	}

	if proto == "SSL" || proto == "SASL_SSL" {
		tlsCfg := &tls.Config{InsecureSkipVerify: s.TLS.InsecureSkipVerify}

		if caPath := strings.TrimSpace(s.TLS.CAFile); caPath != "" {
			caBytes, err := os.ReadFile(caPath)
			if err != nil {
				return nil, fmt.Errorf("failed to read tls ca_file %q: %w", caPath, err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(caBytes) {
				return nil, fmt.Errorf("failed to parse tls ca_file %q: no PEM certificates found", caPath)
			}
			tlsCfg.RootCAs = pool
		}

		if s.TLS.CertFile != "" || s.TLS.KeyFile != "" {
			if s.TLS.CertFile == "" || s.TLS.KeyFile == "" {
				return nil, errors.New("both tls cert_file and key_file are required for mTLS")
			}
			cert, err := tls.LoadX509KeyPair(s.TLS.CertFile, s.TLS.KeyFile)
			if err != nil {
				return nil, fmt.Errorf("failed to load tls client certificate: %w", err)
			}
			tlsCfg.Certificates = []tls.Certificate{cert}
		}

		d.TLS = tlsCfg
	}

	if proto == "SASL_SSL" || proto == "SASL_PLAINTEXT" {
		mech := strings.ToUpper(strings.TrimSpace(s.SASL.Mechanism))
		if mech == "" {
			mech = "PLAIN"
		}
		password, err := s.SASL.resolvePassword()
		if err != nil {
			return nil, err
		}
		switch mech {
		case "PLAIN":
			d.SASLMechanism = plain.Mechanism{Username: s.SASL.Username, Password: password}
		case "SCRAM-SHA-256":
			m, err := scram.Mechanism(scram.SHA256, s.SASL.Username, password)
			if err != nil {
				return nil, fmt.Errorf("failed to create SCRAM-SHA-256 mechanism: %w", err)
			}
			d.SASLMechanism = m
		case "SCRAM-SHA-512":
			m, err := scram.Mechanism(scram.SHA512, s.SASL.Username, password)
			if err != nil {
				return nil, fmt.Errorf("failed to create SCRAM-SHA-512 mechanism: %w", err)
			}
			d.SASLMechanism = m
		default:
			return nil, fmt.Errorf("unsupported sasl mechanism: %s", mech)
		}
	}

	return d, nil
}

// RetryConfig configures application-level retry with exponential backoff.
type RetryConfig struct {
	MaxAttempts int      `json:"max_attempts" yaml:"max_attempts"`
	BackoffMin  Duration `json:"backoff_min" yaml:"backoff_min"`
	BackoffMax  Duration `json:"backoff_max" yaml:"backoff_max"`
}

// ProducerConfig configures the outbound (egress) Kafka stream. It is also
// used for dead-letter queues, where only brokers/topic/security are relevant.
type ProducerConfig struct {
	Brokers                []string `json:"brokers" yaml:"brokers"`
	Topic                  string   `json:"topic" yaml:"topic"`
	MaxAttempts            int      `json:"max_attempts" yaml:"max_attempts"`
	BatchSize              int      `json:"batch_size" yaml:"batch_size"`
	BatchBytes             int64    `json:"batch_bytes" yaml:"batch_bytes"`
	BatchTimeout           Duration `json:"batch_timeout" yaml:"batch_timeout"`
	ReadTimeout            Duration `json:"read_timeout" yaml:"read_timeout"`
	WriteTimeout           Duration `json:"write_timeout" yaml:"write_timeout"`
	RequiredAcks           int      `json:"required_acks" yaml:"required_acks"` // -1 = all
	Async                  bool     `json:"async" yaml:"async"`
	Compression            string   `json:"compression" yaml:"compression"` // none | gzip | snappy | lz4 | zstd
	AllowAutoTopicCreation bool     `json:"allow_auto_topic_creation" yaml:"allow_auto_topic_creation"`

	Security SecurityConfig  `json:"security" yaml:"security"`
	Retry    RetryConfig     `json:"retry" yaml:"retry"`
	DLQ      *ProducerConfig `json:"dlq" yaml:"dlq"`
}

func (c *ProducerConfig) validate(name string) error {
	if len(c.Brokers) == 0 {
		return fmt.Errorf("%s: brokers must not be empty", name)
	}
	if strings.TrimSpace(c.Topic) == "" {
		return fmt.Errorf("%s: topic must not be empty", name)
	}
	if err := c.Security.validate(); err != nil {
		return fmt.Errorf("%s security: %w", name, err)
	}
	if c.DLQ != nil {
		if err := c.DLQ.validate(name + " dlq"); err != nil {
			return err
		}
		if c.DLQ.Topic == c.Topic && equalStrings(c.DLQ.Brokers, c.Brokers) {
			return fmt.Errorf("%s: dlq topic must differ from the source topic", name)
		}
	}
	return nil
}

// ConsumerTimeouts configures the internal processing timeouts of the
// inbound (ingress) stream.
type ConsumerTimeouts struct {
	DryRun    Duration `json:"dry_run" yaml:"dry_run"`
	BackendOp Duration `json:"backend_op" yaml:"backend_op"`
	Commit    Duration `json:"commit" yaml:"commit"`
}

// ConsumerConfig configures the inbound (ingress) Kafka stream.
type ConsumerConfig struct {
	Brokers     []string `json:"brokers" yaml:"brokers"`
	GroupID     string   `json:"group_id" yaml:"group_id"`
	GroupTopics []string `json:"group_topics" yaml:"group_topics"`
	Topic       string   `json:"topic" yaml:"topic"`
	Partition   int      `json:"partition" yaml:"partition"`
	// Readers controls how many concurrent Kafka reader goroutines are
	// started; defaults to 1 when unset or non-positive.
	Readers                int      `json:"readers" yaml:"readers"`
	QueueCapacity          int      `json:"queue_capacity" yaml:"queue_capacity"`
	MinBytes               int      `json:"min_bytes" yaml:"min_bytes"`
	MaxBytes               int      `json:"max_bytes" yaml:"max_bytes"`
	MaxWait                Duration `json:"max_wait" yaml:"max_wait"`
	ReadBatchTimeout       Duration `json:"read_batch_timeout" yaml:"read_batch_timeout"`
	ReadLagInterval        Duration `json:"read_lag_interval" yaml:"read_lag_interval"`
	HeartbeatInterval      Duration `json:"heartbeat_interval" yaml:"heartbeat_interval"`
	CommitInterval         Duration `json:"commit_interval" yaml:"commit_interval"`
	PartitionWatchInterval Duration `json:"partition_watch_interval" yaml:"partition_watch_interval"`
	WatchPartitionChanges  bool     `json:"watch_partition_changes" yaml:"watch_partition_changes"`
	SessionTimeout         Duration `json:"session_timeout" yaml:"session_timeout"`
	RebalanceTimeout       Duration `json:"rebalance_timeout" yaml:"rebalance_timeout"`
	JoinGroupBackoff       Duration `json:"join_group_backoff" yaml:"join_group_backoff"`
	RetentionTime          Duration `json:"retention_time" yaml:"retention_time"`
	StartOffset            int64    `json:"start_offset" yaml:"start_offset"`
	ReadBackoffMin         Duration `json:"read_backoff_min" yaml:"read_backoff_min"`
	ReadBackoffMax         Duration `json:"read_backoff_max" yaml:"read_backoff_max"`
	IsolationLevel         int8     `json:"isolation_level" yaml:"isolation_level"`
	MaxAttempts            int      `json:"max_attempts" yaml:"max_attempts"`
	OffsetOutOfRangeError  bool     `json:"offset_out_of_range_error" yaml:"offset_out_of_range_error"`

	Security SecurityConfig   `json:"security" yaml:"security"`
	Timeouts ConsumerTimeouts `json:"timeouts" yaml:"timeouts"`
	DLQ      *ProducerConfig  `json:"dlq" yaml:"dlq"`
}

func (c *ConsumerConfig) validate() error {
	if len(c.Brokers) == 0 {
		return errors.New("brokers must not be empty")
	}
	if c.Topic == "" && len(c.GroupTopics) == 0 {
		return errors.New("either topic or group_topics must be set")
	}
	if c.Topic != "" && len(c.GroupTopics) > 0 {
		return errors.New("topic and group_topics are mutually exclusive")
	}
	if c.Topic == "" && c.Partition != 0 {
		return errors.New("partition can only be set together with a single topic")
	}
	if err := c.Security.validate(); err != nil {
		return fmt.Errorf("security: %w", err)
	}
	if c.DLQ != nil {
		if err := c.DLQ.validate("dlq"); err != nil {
			return err
		}
		if c.DLQ.Topic == c.Topic && equalStrings(c.DLQ.Brokers, c.Brokers) {
			return errors.New("dlq topic must differ from the source topic")
		}
	}
	return nil
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// applyDefaults fills in zero-valued fields with production-safe defaults.
func (c *ConsumerConfig) applyDefaults() {
	if c.Readers <= 0 {
		c.Readers = 1
	}
	if c.MinBytes <= 0 {
		c.MinBytes = 10e3
	}
	if c.MaxBytes <= 0 {
		c.MaxBytes = 16e6
	}
	if c.Timeouts.DryRun <= 0 {
		c.Timeouts.DryRun = Duration(10 * time.Second)
	}
	if c.Timeouts.BackendOp <= 0 {
		c.Timeouts.BackendOp = Duration(30 * time.Second)
	}
	if c.Timeouts.Commit <= 0 {
		c.Timeouts.Commit = Duration(10 * time.Second)
	}
}

// ReaderCount returns the effective number of concurrent readers.
func (c *ConsumerConfig) ReaderCount() int {
	if c.Readers <= 0 {
		return 1
	}
	return c.Readers
}

// dialer builds the Kafka dialer for this config. When no security section is
// configured, a plain (unauthenticated) dialer with a 10s timeout is used.
func (c *ConsumerConfig) dialer() (*kafka.Dialer, error) {
	if c.Security.Protocol == "" {
		return &kafka.Dialer{Timeout: 10 * time.Second}, nil
	}
	return c.Security.buildDialer()
}

// dialer builds the Kafka dialer for this config; see ConsumerConfig.dialer.
func (c *ProducerConfig) dialer() (*kafka.Dialer, error) {
	if c.Security.Protocol == "" {
		return &kafka.Dialer{Timeout: 10 * time.Second}, nil
	}
	return c.Security.buildDialer()
}

// LoadConsumerConfigFile loads and validates an ingress stream configuration
// from a YAML or JSON file.
func LoadConsumerConfigFile(path string) (*ConsumerConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read kafka consumer config %q: %w", path, err)
	}
	cfg := &ConsumerConfig{}
	if err := unmarshalConfig(b, cfg); err != nil {
		return nil, fmt.Errorf("failed to parse kafka consumer config %q: %w", path, err)
	}
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("invalid kafka consumer config %q: %w", path, err)
	}
	return cfg, nil
}

// LoadProducerConfigFile loads and validates an egress stream configuration
// from a YAML or JSON file.
func LoadProducerConfigFile(path string) (*ProducerConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read kafka producer config %q: %w", path, err)
	}
	cfg := &ProducerConfig{}
	if err := unmarshalConfig(b, cfg); err != nil {
		return nil, fmt.Errorf("failed to parse kafka producer config %q: %w", path, err)
	}
	if err := cfg.validate("producer"); err != nil {
		return nil, fmt.Errorf("invalid kafka producer config %q: %w", path, err)
	}
	return cfg, nil
}

// unmarshalConfig parses YAML or JSON into v. JSON is valid YAML, so a single
// YAML pass handles both.
func unmarshalConfig(b []byte, v interface{}) error {
	return yaml.Unmarshal(b, v)
}
