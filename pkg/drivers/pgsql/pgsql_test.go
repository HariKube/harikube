package pgsql

import (
	"strings"
	"testing"

	pkgttl "github.com/k3s-io/kine/pkg/tls"
)

func TestPrepareConfigSeparateHistoryFlag(t *testing.T) {
	cfg, separateHistory, err := prepareForkConfig("postgres:postgres@localhost/kubernetes?_kine_separate_history=true", pkgttl.Config{})
	if err != nil {
		t.Fatalf("prepareForkConfig() error = %v", err)
	}
	if !separateHistory {
		t.Fatal("prepareForkConfig() did not enable separate history flag")
	}
	if got := cfg.RuntimeParams[separateHistoryFlag]; got != "" {
		t.Fatalf("prepareForkConfig() left %q runtime param behind: %q", separateHistoryFlag, got)
	}
}

func TestPrepareConfigSeparateHistoryFlagDisabledByDefault(t *testing.T) {
	cfg, separateHistory, err := prepareForkConfig("postgres:postgres@localhost/kubernetes", pkgttl.Config{})
	if err != nil {
		t.Fatalf("prepareForkConfig() error = %v", err)
	}
	if separateHistory {
		t.Fatal("prepareForkConfig() unexpectedly enabled separate history flag")
	}
	if cfg.Database != "kubernetes" {
		t.Fatalf("prepareForkConfig() database = %q, want kubernetes", cfg.Database)
	}
}

func TestForkSchemaIncludesLabelsKineIDIndex(t *testing.T) {
	applyForkSchema()

	const want = "CREATE INDEX IF NOT EXISTS kine_labels_id_index ON kine_labels (kine_id, name, value)"
	if !strings.Contains(strings.Join(schema, "\n"), want) {
		t.Fatalf("fork schema missing expected statement: %q", want)
	}
}
