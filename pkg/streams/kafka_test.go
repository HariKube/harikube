package streams

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k3s-io/kine/pkg/util"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// writeConfigFile writes content to a temp file and returns its path.
func writeConfigFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

// Tests for file-based ingress (consumer) configuration: LoadConsumerConfigFile
// must validate the config, apply defaults, and correctly derive the reader
// count.

func TestLoadConsumerConfigFile_ReadersDefaultWhenZero(t *testing.T) {
	path := writeConfigFile(t, "ingress.yaml", `
brokers: ["127.0.0.1:9092"]
topic: test
readers: 0
`)
	cfg, err := LoadConsumerConfigFile(path)
	if err != nil {
		t.Fatalf("LoadConsumerConfigFile returned error: %v", err)
	}
	if got := cfg.ReaderCount(); got != 1 {
		t.Fatalf("expected reader count to default to 1 when configured 0, got %d", got)
	}
}

func TestLoadConsumerConfigFile_ReadersDefaultWhenNegative(t *testing.T) {
	path := writeConfigFile(t, "ingress.yaml", `
brokers: ["127.0.0.1:9092"]
topic: test
readers: -5
`)
	cfg, err := LoadConsumerConfigFile(path)
	if err != nil {
		t.Fatalf("LoadConsumerConfigFile returned error: %v", err)
	}
	if got := cfg.ReaderCount(); got != 1 {
		t.Fatalf("expected reader count to default to 1 when configured negative, got %d", got)
	}
}

func TestLoadConsumerConfigFile_ReadersPreservesPositive(t *testing.T) {
	path := writeConfigFile(t, "ingress.yaml", `
brokers: ["127.0.0.1:9092"]
topic: test
readers: 3
`)
	cfg, err := LoadConsumerConfigFile(path)
	if err != nil {
		t.Fatalf("LoadConsumerConfigFile returned error: %v", err)
	}
	if got := cfg.ReaderCount(); got != 3 {
		t.Fatalf("expected reader count to be preserved when configured positive (3), got %d", got)
	}
}

func TestLoadConsumerConfigFile_DurationStrings(t *testing.T) {
	path := writeConfigFile(t, "ingress.yaml", `
brokers: ["127.0.0.1:9092"]
topic: test
max_wait: 500ms
session_timeout: 10s
timeouts:
  dry_run: 5s
`)
	cfg, err := LoadConsumerConfigFile(path)
	if err != nil {
		t.Fatalf("LoadConsumerConfigFile returned error: %v", err)
	}
	if got := time.Duration(cfg.MaxWait); got != 500*time.Millisecond {
		t.Fatalf("expected max_wait 500ms, got %s", got)
	}
	if got := time.Duration(cfg.SessionTimeout); got != 10*time.Second {
		t.Fatalf("expected session_timeout 10s, got %s", got)
	}
	if got := time.Duration(cfg.Timeouts.DryRun); got != 5*time.Second {
		t.Fatalf("expected dry_run timeout 5s, got %s", got)
	}
}

func TestLoadConsumerConfigFile_DurationIntegersAreMilliseconds(t *testing.T) {
	path := writeConfigFile(t, "ingress.yaml", `
brokers: ["127.0.0.1:9092"]
topic: test
max_wait: 250
`)
	cfg, err := LoadConsumerConfigFile(path)
	if err != nil {
		t.Fatalf("LoadConsumerConfigFile returned error: %v", err)
	}
	if got := time.Duration(cfg.MaxWait); got != 250*time.Millisecond {
		t.Fatalf("expected bare integer max_wait to be interpreted as milliseconds (250ms), got %s", got)
	}
}

func TestLoadConsumerConfigFile_AppliesDefaults(t *testing.T) {
	path := writeConfigFile(t, "ingress.yaml", `
brokers: ["127.0.0.1:9092"]
topic: test
`)
	cfg, err := LoadConsumerConfigFile(path)
	if err != nil {
		t.Fatalf("LoadConsumerConfigFile returned error: %v", err)
	}
	if cfg.MinBytes != 10e3 {
		t.Fatalf("expected min_bytes default 10000, got %d", cfg.MinBytes)
	}
	if cfg.MaxBytes != 16e6 {
		t.Fatalf("expected max_bytes default 16000000, got %d", cfg.MaxBytes)
	}
	if time.Duration(cfg.Timeouts.DryRun) != 10*time.Second {
		t.Fatalf("expected dry_run default 10s, got %s", time.Duration(cfg.Timeouts.DryRun))
	}
	if time.Duration(cfg.Timeouts.BackendOp) != 30*time.Second {
		t.Fatalf("expected backend_op default 30s, got %s", time.Duration(cfg.Timeouts.BackendOp))
	}
	if time.Duration(cfg.Timeouts.Commit) != 10*time.Second {
		t.Fatalf("expected commit default 10s, got %s", time.Duration(cfg.Timeouts.Commit))
	}
}

func TestLoadConsumerConfigFile_Validation(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"no brokers", "topic: test\n"},
		{"no topic", "brokers: [\"127.0.0.1:9092\"]\n"},
		{"topic and group_topics", "brokers: [\"127.0.0.1:9092\"]\ntopic: a\ngroup_topics: [b]\n"},
		{"partition without topic", "brokers: [\"127.0.0.1:9092\"]\ngroup_topics: [b]\npartition: 2\n"},
		{"dlq same as source", "brokers: [\"127.0.0.1:9092\"]\ntopic: a\ndlq:\n  brokers: [\"127.0.0.1:9092\"]\n  topic: a\n"},
		{"bad protocol", "brokers: [\"127.0.0.1:9092\"]\ntopic: a\nsecurity:\n  protocol: NOPE\n"},
		{"sasl without username", "brokers: [\"127.0.0.1:9092\"]\ntopic: a\nsecurity:\n  protocol: SASL_PLAINTEXT\n  sasl:\n    mechanism: PLAIN\n    password_env: SOME_PASSWORD\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfigFile(t, "ingress.yaml", tc.content)
			if _, err := LoadConsumerConfigFile(path); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

func TestLoadConsumerConfigFile_EmbeddedDLQ(t *testing.T) {
	path := writeConfigFile(t, "ingress.yaml", `
brokers: ["127.0.0.1:9092"]
topic: events
dlq:
  brokers: ["127.0.0.1:9092"]
  topic: events-dlq
`)
	cfg, err := LoadConsumerConfigFile(path)
	if err != nil {
		t.Fatalf("LoadConsumerConfigFile returned error: %v", err)
	}
	if cfg.DLQ == nil {
		t.Fatal("expected DLQ config to be loaded")
	}
	if cfg.DLQ.Topic != "events-dlq" {
		t.Fatalf("expected DLQ topic events-dlq, got %q", cfg.DLQ.Topic)
	}
}

// Tests for file-based egress (producer) configuration.

func TestLoadProducerConfigFile_Valid(t *testing.T) {
	path := writeConfigFile(t, "egress.yaml", `
brokers: ["127.0.0.1:9092"]
topic: changes
compression: snappy
retry:
  max_attempts: 5
  backoff_min: 200ms
  backoff_max: 10s
`)
	cfg, err := LoadProducerConfigFile(path)
	if err != nil {
		t.Fatalf("LoadProducerConfigFile returned error: %v", err)
	}
	if cfg.Topic != "changes" {
		t.Fatalf("expected topic changes, got %q", cfg.Topic)
	}
	if cfg.Retry.MaxAttempts != 5 {
		t.Fatalf("expected retry max_attempts 5, got %d", cfg.Retry.MaxAttempts)
	}
	if got := time.Duration(cfg.Retry.BackoffMax); got != 10*time.Second {
		t.Fatalf("expected retry backoff_max 10s, got %s", got)
	}
}

func TestLoadProducerConfigFile_Validation(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"no brokers", "topic: changes\n"},
		{"no topic", "brokers: [\"127.0.0.1:9092\"]\n"},
		{"dlq same as source", "brokers: [\"127.0.0.1:9092\"]\ntopic: a\ndlq:\n  brokers: [\"127.0.0.1:9092\"]\n  topic: a\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfigFile(t, "egress.yaml", tc.content)
			if _, err := LoadProducerConfigFile(path); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

// Tests for file-based security configuration: SecurityConfig.buildDialer must
// load TLS/SASL settings from the config file and fail fast on bad input.

func TestBuildDialer_PLAINTEXT(t *testing.T) {
	sec := SecurityConfig{Protocol: "PLAINTEXT"}
	d, err := sec.buildDialer()
	if err != nil {
		t.Fatalf("expected no error for PLAINTEXT, got: %v", err)
	}
	if d == nil {
		t.Fatal("expected non-nil dialer for PLAINTEXT")
	}
	if d.TLS != nil {
		t.Fatal("expected no TLS for PLAINTEXT, got TLS config present")
	}
	if d.SASLMechanism != nil {
		t.Fatalf("expected no SASL mechanism for PLAINTEXT, got %T", d.SASLMechanism)
	}
}

func TestBuildDialer_SSL_ServerAuth(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	caPEM := generateSelfSignedCAPEM(t)
	if err := os.WriteFile(caFile, caPEM, 0644); err != nil {
		t.Fatal(err)
	}

	sec := SecurityConfig{Protocol: "SSL", TLS: TLSConfig{CAFile: caFile}}
	d, err := sec.buildDialer()
	if err != nil {
		t.Fatalf("expected no error for SSL server-auth, got: %v", err)
	}
	if d.TLS == nil {
		t.Fatal("expected TLS config to be present for SSL protocol")
	}
	if d.TLS.RootCAs == nil {
		t.Fatal("expected RootCAs to be set from ca_file")
	}
	if len(d.TLS.Certificates) != 0 {
		t.Fatalf("expected no client certificates for server-auth-only SSL, got %d", len(d.TLS.Certificates))
	}
}

func TestBuildDialer_SSL_FailsFastOnUnreadableCA(t *testing.T) {
	sec := SecurityConfig{Protocol: "SSL", TLS: TLSConfig{CAFile: "/nonexistent/ca.pem"}}
	if _, err := sec.buildDialer(); err == nil {
		t.Fatal("expected error for unreadable ca_file, got nil")
	}
}

func TestBuildDialer_SSL_FailsFastOnInvalidCAPEM(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, []byte("not-a-pem"), 0644); err != nil {
		t.Fatal(err)
	}
	sec := SecurityConfig{Protocol: "SSL", TLS: TLSConfig{CAFile: caFile}}
	if _, err := sec.buildDialer(); err == nil {
		t.Fatal("expected error for invalid CA PEM, got nil")
	}
}

func TestBuildDialer_SASL_PLAINTEXT_PlainAndScram(t *testing.T) {
	t.Setenv("KAFKA_TEST_SASL_PASSWORD", "pass")

	base := SASLConfig{Username: "user", PasswordEnv: "KAFKA_TEST_SASL_PASSWORD"}

	// PLAIN
	sec := SecurityConfig{Protocol: "SASL_PLAINTEXT", SASL: base}
	sec.SASL.Mechanism = "PLAIN"
	d, err := sec.buildDialer()
	if err != nil {
		t.Fatalf("expected no error for SASL PLAIN, got: %v", err)
	}
	if d.SASLMechanism == nil {
		t.Fatal("expected SASL mechanism for PLAIN to be set")
	}
	if got := d.SASLMechanism.Name(); got != "PLAIN" {
		t.Fatalf("expected SASL mechanism name 'PLAIN', got %q", got)
	}
	if d.TLS != nil {
		t.Fatal("expected no TLS for SASL_PLAINTEXT")
	}

	// SCRAM-SHA-256
	sec.SASL.Mechanism = "SCRAM-SHA-256"
	if _, err := sec.buildDialer(); err != nil {
		t.Fatalf("expected no error for SCRAM-SHA-256, got: %v", err)
	}

	// SCRAM-SHA-512
	sec.SASL.Mechanism = "SCRAM-SHA-512"
	if _, err := sec.buildDialer(); err != nil {
		t.Fatalf("expected no error for SCRAM-SHA-512, got: %v", err)
	}
}

func TestBuildDialer_SASL_PasswordFromFile(t *testing.T) {
	pwFile := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(pwFile, []byte("s3cret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sec := SecurityConfig{
		Protocol: "SASL_PLAINTEXT",
		SASL:     SASLConfig{Mechanism: "PLAIN", Username: "user", PasswordFile: pwFile},
	}
	d, err := sec.buildDialer()
	if err != nil {
		t.Fatalf("expected no error for password_file, got: %v", err)
	}
	if d.SASLMechanism == nil {
		t.Fatal("expected SASL mechanism to be set")
	}
}

func TestBuildDialer_InvalidProtocolOrMechanism(t *testing.T) {
	if _, err := (&SecurityConfig{Protocol: "NO_SUCH_PROTOCOL"}).buildDialer(); err == nil {
		t.Fatal("expected error for invalid protocol, got nil")
	}
	sec := SecurityConfig{
		Protocol: "SASL_SSL",
		SASL:     SASLConfig{Mechanism: "NO_SUCH_MECH", Username: "user", Password: "pass"},
	}
	if _, err := sec.buildDialer(); err == nil {
		t.Fatal("expected error for invalid SASL mechanism, got nil")
	}
}

// Test that a full ingress config file with security section loads and builds
// a dialer without the legacy KAFKA_* environment variables.
func TestLoadConsumerConfigFile_WithSecurity(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, generateSelfSignedCAPEM(t), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KAFKA_TEST_SASL_PASSWORD", "pass")

	path := writeConfigFile(t, "ingress.yaml", `
brokers: ["127.0.0.1:9092"]
topic: events
security:
  protocol: SASL_SSL
  tls:
    ca_file: `+caFile+`
  sasl:
    mechanism: SCRAM-SHA-512
    username: kine
    password_env: KAFKA_TEST_SASL_PASSWORD
`)
	cfg, err := LoadConsumerConfigFile(path)
	if err != nil {
		t.Fatalf("LoadConsumerConfigFile returned error: %v", err)
	}
	d, err := cfg.dialer()
	if err != nil {
		t.Fatalf("expected dialer to build from config file, got: %v", err)
	}
	if d.TLS == nil {
		t.Fatal("expected TLS from security section")
	}
	if d.SASLMechanism == nil {
		t.Fatal("expected SASL mechanism from security section")
	}
}

// Tests for the legacy base64-JSON environment-based configuration, kept for
// backwards compatibility.

func mustBase64Config(t *testing.T, m map[string]interface{}) string {
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func TestGetReaderCountFromConfig_LegacyDefaultsWhenZero(t *testing.T) {
	enc := mustBase64Config(t, map[string]interface{}{
		"brokers": []string{"127.0.0.1:9092"},
		"topic":   "test",
		"readers": 0,
	})
	count, err := GetReaderCountFromConfig(enc)
	if err != nil {
		t.Fatalf("GetReaderCountFromConfig returned error: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected reader count to default to 1 when configured 0, got %d", count)
	}
}

func TestGetReaderCountFromConfig_LegacyDefaultsWhenNegative(t *testing.T) {
	enc := mustBase64Config(t, map[string]interface{}{
		"brokers": []string{"127.0.0.1:9092"},
		"topic":   "test",
		"readers": -5,
	})
	count, err := GetReaderCountFromConfig(enc)
	if err != nil {
		t.Fatalf("GetReaderCountFromConfig returned error: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected reader count to default to 1 when configured negative, got %d", count)
	}
}

func TestGetReaderCountFromConfig_LegacyPreservesPositive(t *testing.T) {
	enc := mustBase64Config(t, map[string]interface{}{
		"brokers": []string{"127.0.0.1:9092"},
		"topic":   "test",
		"readers": 3,
	})
	count, err := GetReaderCountFromConfig(enc)
	if err != nil {
		t.Fatalf("GetReaderCountFromConfig returned error: %v", err)
	}
	if count != 3 {
		t.Fatalf("expected reader count to be preserved when configured positive (3), got %d", count)
	}
}

func TestLoadLegacyConsumerConfig_Valid(t *testing.T) {
	enc := mustBase64Config(t, map[string]interface{}{
		"brokers": []string{"127.0.0.1:9092"},
		"topic":   "test",
		"readers": 2,
	})
	cfg, err := LoadLegacyConsumerConfig(enc, "")
	if err != nil {
		t.Fatalf("LoadLegacyConsumerConfig returned error: %v", err)
	}
	if got := cfg.ReaderCount(); got != 2 {
		t.Fatalf("expected reader count 2, got %d", got)
	}
}

func TestBuildKafkaDialer_LegacyEnv(t *testing.T) {
	t.Setenv("KAFKA_PROTOCOL", "PLAINTEXT")
	d, err := BuildKafkaDialerFromEnv()
	if err != nil {
		t.Fatalf("expected no error for legacy PLAINTEXT, got: %v", err)
	}
	if d == nil || d.TLS != nil || d.SASLMechanism != nil {
		t.Fatal("expected plain dialer for legacy PLAINTEXT")
	}

	t.Setenv("KAFKA_PROTOCOL", "SASL_SSL")
	t.Setenv("KAFKA_SASL_MECHANISM", "PLAIN")
	t.Setenv("KAFKA_SASL_USERNAME", "user")
	t.Setenv("KAFKA_SASL_PASSWORD", "pass")
	d, err = BuildKafkaDialerFromEnv()
	if err != nil {
		t.Fatalf("expected no error for legacy SASL_SSL, got: %v", err)
	}
	if d.SASLMechanism == nil {
		t.Fatal("expected SASL mechanism for legacy SASL_SSL")
	}

	t.Setenv("KAFKA_PROTOCOL", "NO_SUCH_PROTOCOL")
	if _, err := BuildKafkaDialerFromEnv(); err == nil {
		t.Fatal("expected error for invalid legacy protocol, got nil")
	}
}

// The following test asserts the expected behavior for the consumer's
// dry-run validation path: when the Kubernetes client configuration cannot
// be created/loaded (for example an invalid kubeconfig path), the
// performKubernetesDryRun helper should return an error — and the consumer
// logic (StartKafkaConsumer) is expected to treat that as a validation
// failure that results in the message being routed to the DLQ rather than
// silently succeeding.
func TestPerformKubernetesDryRun_InvalidKubeconfig_CausesError(t *testing.T) {
	obj := map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata": map[string]interface{}{
			"name":      "test-pod",
			"namespace": "default",
		},
	}
	b, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}

	err = performKubernetesDryRun(context.Background(), "/nonexistent/does-not-exist-kubeconfig", "/registry/pods/default/create", "create", b)
	if err == nil {
		t.Fatal("expected performKubernetesDryRun to return an error when kubeconfig cannot be loaded, got nil")
	}
}

// applyDefaultNamespace is a small test-local helper that encodes the
// namespace-defaulting policy that StartKafkaConsumer's create branch was
// observed to perform: only namespaced resources should receive a
// metadata.namespace="default" when missing; cluster-scoped resources must
// not be assigned a namespace.
func applyDefaultNamespace(obj *unstructured.Unstructured) {
	gvk := obj.GroupVersionKind()
	_, _, namespaced := util.GetResourceMappingByGVK(gvk)
	if namespaced {
		if obj.GetNamespace() == "" {
			obj.SetNamespace("default")
		}
	}
}

func TestDefaulting_DoesNotApplyToClusterScopedResources(t *testing.T) {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion("rbac.authorization.k8s.io/v1")
	obj.SetKind("ClusterRole")
	obj.SetName("test-clusterrole")

	applyDefaultNamespace(obj)

	if obj.GetNamespace() != "" {
		t.Fatalf("cluster-scoped resource ClusterRole should not receive a default namespace, got %q", obj.GetNamespace())
	}
}

func TestDefaulting_AppliesToNamespacedResources(t *testing.T) {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion("v1")
	obj.SetKind("ConfigMap")
	obj.SetName("test-cm")

	applyDefaultNamespace(obj)

	if obj.GetNamespace() != "default" {
		t.Fatalf("namespaced resource ConfigMap should receive default namespace 'default' when missing, got %q", obj.GetNamespace())
	}
}

// generateSelfSignedCAPEM creates a self-signed CA certificate in PEM form
// for tests that need a parseable CA file.
func generateSelfSignedCAPEM(t *testing.T) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
