package mysql

import (
	cryptotls "crypto/tls"
	"testing"
)

func TestPrepareConfigSeparateHistoryFlag(t *testing.T) {
	cfg, separateHistory, err := prepareForkConfig("user:pass@tcp(localhost:3306)/kubernetes?_kine_separate_history=true", &cryptotls.Config{})
	if err != nil {
		t.Fatalf("prepareForkConfig() error = %v", err)
	}
	if !separateHistory {
		t.Fatal("prepareForkConfig() did not enable separate history flag")
	}
	if _, ok := cfg.Params[separateHistoryFlag]; ok {
		t.Fatalf("prepareForkConfig() left %q in DSN params", separateHistoryFlag)
	}
}

func TestPrepareConfigSeparateHistoryFlagDisabledByDefault(t *testing.T) {
	cfg, separateHistory, err := prepareForkConfig("user:pass@tcp(localhost:3306)/kubernetes", nil)
	if err != nil {
		t.Fatalf("prepareForkConfig() error = %v", err)
	}
	if separateHistory {
		t.Fatal("prepareForkConfig() unexpectedly enabled separate history flag")
	}
	if cfg.DBName != "kubernetes" {
		t.Fatalf("prepareForkConfig() DBName = %q, want kubernetes", cfg.DBName)
	}
}
