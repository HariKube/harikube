package pgsql

import (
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
