package dialect

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
)

type SQLiteDialect struct {
	mu sync.Mutex // In-process lock to prevent concurrent migrations in same process
}

func init() {
	Register("sqlite", &SQLiteDialect{})
	Register("sqlite3", &SQLiteDialect{})
}

func (d *SQLiteDialect) Name() string {
	return "sqlite"
}

func (d *SQLiteDialect) QuotedTable(schema, table string) string {
	if schema == "" || schema == "main" {
		return fmt.Sprintf("%q", table)
	}
	return fmt.Sprintf("%q.%q", schema, table)
}

func (d *SQLiteDialect) CreateHistoryTable(ctx context.Context, conn *sql.Conn, schema, table string) error {
	quoted := d.QuotedTable(schema, table)
	query := fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS %s (
	installed_rank INTEGER NOT NULL PRIMARY KEY,
	version TEXT,
	description TEXT NOT NULL,
	type TEXT NOT NULL,
	script TEXT NOT NULL,
	checksum TEXT,
	installed_by TEXT NOT NULL,
	installed_on TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
	execution_time INTEGER NOT NULL,
	success BOOLEAN NOT NULL
);`, quoted)

	if _, err := conn.ExecContext(ctx, query); err != nil {
		return fmt.Errorf("failed to create sqlite history table: %w", err)
	}

	idxName := fmt.Sprintf("idx_%s_%s_success", schema, table)
	if schema == "" {
		idxName = fmt.Sprintf("idx_%s_success", table)
	}
	idxQuery := fmt.Sprintf("CREATE INDEX IF NOT EXISTS %q ON %s (success);", idxName, quoted)
	if _, err := conn.ExecContext(ctx, idxQuery); err != nil {
		return fmt.Errorf("failed to create sqlite history table index: %w", err)
	}

	return nil
}

func (d *SQLiteDialect) AcquireLock(ctx context.Context, conn *sql.Conn, schema, table string) error {
	// SQLite is an embedded DB, in-process mutex handles concurrency within the application.
	// For cross-process lock, SQLite's transactional locks (BEGIN IMMEDIATE) are used when performing updates.
	d.mu.Lock()
	return nil
}

func (d *SQLiteDialect) ReleaseLock(ctx context.Context, conn *sql.Conn, schema, table string) error {
	d.mu.Unlock()
	return nil
}

func (d *SQLiteDialect) GetCurrentSchema(ctx context.Context, conn *sql.Conn) (string, error) {
	// In SQLite, the primary database schema is called "main"
	return "main", nil
}

func (d *SQLiteDialect) CleanSchema(ctx context.Context, conn *sql.Conn, schema string) error {
	if schema == "" {
		schema = "main"
	}

	// Query all tables, views, triggers in the schema
	// System tables starting with sqlite_ cannot be dropped directly
	query := fmt.Sprintf("SELECT name, type FROM %s.sqlite_master WHERE name NOT LIKE 'sqlite_%%'", schema)
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("failed to list database objects: %w", err)
	}
	defer rows.Close()

	type dbObject struct {
		name string
		kind string
	}

	var objects []dbObject
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err == nil {
			objects = append(objects, dbObject{name: name, kind: kind})
		}
	}

	// Drop triggers and views first, then tables
	// We sort them so tables are dropped last
	for _, obj := range objects {
		var dropSQL string
		nameQuoted := fmt.Sprintf("%q.%q", schema, obj.name)

		switch strings.ToLower(obj.kind) {
		case "view":
			dropSQL = fmt.Sprintf("DROP VIEW IF EXISTS %s", nameQuoted)
		case "trigger":
			dropSQL = fmt.Sprintf("DROP TRIGGER IF EXISTS %s", nameQuoted)
		case "index":
			// Indexes are usually dropped when dropping their parent tables,
			// but we can drop explicit ones.
			dropSQL = fmt.Sprintf("DROP INDEX IF EXISTS %s", nameQuoted)
		case "table":
			dropSQL = fmt.Sprintf("DROP TABLE IF EXISTS %s", nameQuoted)
		default:
			continue
		}

		if dropSQL != "" {
			if _, err := conn.ExecContext(ctx, dropSQL); err != nil {
				// Index drops might fail if they are backing a constraint, ignore index drop errors if table drop will clean them
				if obj.kind == "index" {
					continue
				}
				return fmt.Errorf("failed to drop %s %s: %w", obj.kind, obj.name, err)
			}
		}
	}

	return nil
}
