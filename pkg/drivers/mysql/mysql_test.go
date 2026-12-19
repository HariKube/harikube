package mysql

import (
	cryptotls "crypto/tls"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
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

func TestForkSchemaIncludesLabelsKineIDIndex(t *testing.T) {
	applyForkSchema()

	const want = "CREATE INDEX kine_labels_id_index ON kine_labels (kine_id, name, value)"
	if !strings.Contains(strings.Join(schema, "\n"), want) {
		t.Fatalf("schema missing expected index statement %q", want)
	}
	if !strings.Contains(strings.Join(schemaMigrations, "\n"), want) {
		t.Fatalf("schemaMigrations missing expected index statement %q", want)
	}
}

type execFunc func(string, ...any) (sql.Result, error)

func (f execFunc) Exec(q string, args ...any) (sql.Result, error) {
	return f(q, args...)
}

func TestEnsureForkIndexesIdempotent(t *testing.T) {
	const want = "CREATE INDEX kine_labels_id_index ON kine_labels (kine_id, name, value)"

	t.Run("creates index", func(t *testing.T) {
		var gotQuery string
		err := ensureForkIndexes(execFunc(func(q string, args ...any) (sql.Result, error) {
			gotQuery = q
			if len(args) != 0 {
				t.Fatalf("Exec args = %d, want 0", len(args))
			}
			return nil, nil
		}))
		if err != nil {
			t.Fatalf("ensureForkIndexes() error = %v", err)
		}
		if gotQuery != want {
			t.Fatalf("ensureForkIndexes() query = %q, want %q", gotQuery, want)
		}
	})

	t.Run("duplicate index is ignored", func(t *testing.T) {
		err := ensureForkIndexes(execFunc(func(q string, args ...any) (sql.Result, error) {
			return nil, &mysql.MySQLError{Number: 1061}
		}))
		if err != nil {
			t.Fatalf("ensureForkIndexes() error = %v, want nil", err)
		}
	})

	t.Run("missing table returns error", func(t *testing.T) {
		err := ensureForkIndexes(execFunc(func(q string, args ...any) (sql.Result, error) {
			return nil, &mysql.MySQLError{Number: 1146}
		}))
		if err == nil {
			t.Fatal("ensureForkIndexes() error = nil, want non-nil")
		}
	})

	t.Run("non-mysql error returns error", func(t *testing.T) {
		err := ensureForkIndexes(execFunc(func(q string, args ...any) (sql.Result, error) {
			return nil, errors.New("boom")
		}))
		if err == nil {
			t.Fatal("ensureForkIndexes() error = nil, want non-nil")
		}
	})
}
