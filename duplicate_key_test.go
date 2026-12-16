// Copyright 2026 xgfone
// SPDX-License-Identifier: Apache-2.0

package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/xgfone/go-sqlx"
	"github.com/xgfone/go-sqlx/dialect"
)

type failingExecutor struct {
	sqlx.Executor
	err error
}

func (e failingExecutor) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	return nil, e.err
}

func TestMySQLDuplicateKey(t *testing.T) {
	violation := [5]byte{'2', '3', '0', '0', '0'}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"duplicate", &mysql.MySQLError{Number: 1062, SQLState: violation}, true},
		{"without SQLSTATE", &mysql.MySQLError{Number: 1062}, true},
		{"not null", &mysql.MySQLError{Number: 1048, SQLState: violation}, false},
		{"foreign key", &mysql.MySQLError{Number: 1452, SQLState: violation}, false},
		{"lock wait timeout", &mysql.MySQLError{Number: 1205}, false},
		{"unknown code", &mysql.MySQLError{Number: 9999, Message: "Duplicate entry"}, false},
		{"unknown driver", errors.New("Error 1062 (23000): Duplicate entry"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cause := fmt.Errorf("executor: %w", tc.err)
			_, err := sqlx.Insert().SetExecutor(failingExecutor{err: cause}).
				Into("users").Values(1).ExecContext(t.Context())
			if !tc.want {
				if err != cause || errors.Is(err, sqlx.ErrDuplicateKey) {
					t.Fatalf("unexpected classification: %v", err)
				}
				return
			}

			if errors.Unwrap(err) != cause || err.Error() != cause.Error() {
				t.Fatalf("original error changed: %v", err)
			}

			wrapped := fmt.Errorf("insert: %w", err)
			var native *mysql.MySQLError
			if !errors.Is(wrapped, sqlx.ErrDuplicateKey) ||
				!errors.As(wrapped, &native) || native != tc.err {
				t.Fatalf("lost duplicate key or native error: %v", wrapped)
			}
		})
	}
}

func TestMySQLDuplicateKeyConstraints(t *testing.T) {
	dsn := os.Getenv("SQLDB_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("SQLDB_TEST_MYSQL_DSN is not set")
	}

	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal("invalid test DSN")
	}
	if cfg.DBName == "" {
		t.Skip("SQLDB_TEST_MYSQL_DSN needs a database for the temporary table")
	}

	db, err := sqlx.OpenWithOptions("mysql", dsn, sqlx.OpenOptions{
		Connection: dialect.ConnectionOptions{dialect.OptionLocation: time.UTC},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	// Keep the temporary table and all writes on the same connection.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck

	const table = "sqlx_duplicate_key_test"
	_, err = tx.ExecContext(ctx, "CREATE TEMPORARY TABLE "+table+
		" (id INT PRIMARY KEY, name VARCHAR(32) NOT NULL UNIQUE) ENGINE=InnoDB")
	if err != nil {
		t.Fatal(err)
	}

	checkDuplicateKeys(t, ctx, db.WithExecutor(tx), tx, table)
}

func checkDuplicateKeys(t *testing.T, ctx context.Context, db *sqlx.DB, tx *sql.Tx, table string) {
	t.Helper()
	type user struct {
		ID   int    `sql:"id"`
		Name string `sql:"name"`
	}

	users := sqlx.NewOper[user](table).WithDB(db)
	if err := users.Insert(ctx, user{ID: 1, Name: "A"}); err != nil {
		t.Fatal(err)
	}

	_, bareErr := sqlx.Insert().SetExecutor(tx).Into(table).Values(2, "A").ExecContext(ctx)
	rowErr := db.QueryRowContext(ctx, "INSERT INTO "+table+" VALUES (1, 'B')").Scan()
	for name, err := range map[string]error{
		"primary": users.Insert(ctx, user{ID: 1, Name: "B"}),
		"unique":  users.Insert(ctx, user{ID: 2, Name: "A"}),
		"bare tx": bareErr,
		"raw row": sqlx.ClassifyError(rowErr),
	} {
		var native *mysql.MySQLError
		if !errors.Is(err, sqlx.ErrDuplicateKey) ||
			!errors.As(err, &native) || native.Number != 1062 {
			t.Errorf("expected MySQL duplicate key for %s, got %v", name, err)
		}
	}
}
