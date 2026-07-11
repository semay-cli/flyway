package dialect

import (
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
)

type PostgresDialect struct{}

func init() {
	Register("postgres", &PostgresDialect{})
}

func (d *PostgresDialect) Name() string {
	return "postgres"
}

func (d *PostgresDialect) QuotedTable(schema, table string) string {
	if schema == "" {
		return fmt.Sprintf("%q", table)
	}
	return fmt.Sprintf("%q.%q", schema, table)
}

func (d *PostgresDialect) CreateHistoryTable(ctx context.Context, conn *sql.Conn, schema, table string) error {
	quoted := d.QuotedTable(schema, table)
	query := fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS %s (
	installed_rank INT NOT NULL PRIMARY KEY,
	version VARCHAR(50),
	description VARCHAR(200) NOT NULL,
	type VARCHAR(20) NOT NULL,
	script VARCHAR(1000) NOT NULL,
	checksum VARCHAR(64),
	installed_by VARCHAR(100) NOT NULL,
	installed_on TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
	execution_time INT NOT NULL,
	success BOOLEAN NOT NULL
);`, quoted)

	if _, err := conn.ExecContext(ctx, query); err != nil {
		return fmt.Errorf("failed to create history table: %w", err)
	}

	// Create index on success to optimize lookups
	idxName := fmt.Sprintf("idx_%s_%s_success", schema, table)
	if schema == "" {
		idxName = fmt.Sprintf("idx_%s_success", table)
	}
	idxQuery := fmt.Sprintf("CREATE INDEX IF NOT EXISTS %q ON %s (success);", idxName, quoted)
	if _, err := conn.ExecContext(ctx, idxQuery); err != nil {
		return fmt.Errorf("failed to create history table index: %w", err)
	}

	return nil
}

func (d *PostgresDialect) getLockKey(schema, table string) int64 {
	h := fnv.New64a()
	h.Write([]byte(fmt.Sprintf("%s.%s", schema, table)))
	return int64(h.Sum64())
}

func (d *PostgresDialect) AcquireLock(ctx context.Context, conn *sql.Conn, schema, table string) error {
	key := d.getLockKey(schema, table)
	// pg_advisory_lock locks the session, blocking until acquired.
	_, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", key)
	if err != nil {
		return fmt.Errorf("failed to acquire pg advisory lock: %w", err)
	}
	return nil
}

func (d *PostgresDialect) ReleaseLock(ctx context.Context, conn *sql.Conn, schema, table string) error {
	key := d.getLockKey(schema, table)
	_, err := conn.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", key)
	if err != nil {
		return fmt.Errorf("failed to release pg advisory lock: %w", err)
	}
	return nil
}

func (d *PostgresDialect) GetCurrentSchema(ctx context.Context, conn *sql.Conn) (string, error) {
	var schema string
	err := conn.QueryRowContext(ctx, "SELECT current_schema()").Scan(&schema)
	if err != nil {
		return "", fmt.Errorf("failed to get current schema: %w", err)
	}
	return schema, nil
}

func (d *PostgresDialect) CleanSchema(ctx context.Context, conn *sql.Conn, schema string) error {
	// 1. Drop Views
	viewsQuery := "SELECT viewname FROM pg_views WHERE schemaname = $1"
	rows, err := conn.QueryContext(ctx, viewsQuery, schema)
	if err != nil {
		return err
	}
	var views []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err == nil {
			views = append(views, v)
		}
	}
	rows.Close()

	for _, v := range views {
		q := fmt.Sprintf("DROP VIEW IF EXISTS %q.%q CASCADE", schema, v)
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("failed to drop view %s: %w", v, err)
		}
	}

	// 2. Drop Tables
	tablesQuery := "SELECT tablename FROM pg_tables WHERE schemaname = $1"
	rows, err = conn.QueryContext(ctx, tablesQuery, schema)
	if err != nil {
		return err
	}
	var tables []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err == nil {
			tables = append(tables, t)
		}
	}
	rows.Close()

	for _, t := range tables {
		q := fmt.Sprintf("DROP TABLE IF EXISTS %q.%q CASCADE", schema, t)
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("failed to drop table %s: %w", t, err)
		}
	}

	// 3. Drop Sequences
	seqQuery := "SELECT sequencename FROM pg_sequences WHERE schemaname = $1"
	rows, err = conn.QueryContext(ctx, seqQuery, schema)
	if err != nil {
		return err
	}
	var sequences []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err == nil {
			sequences = append(sequences, s)
		}
	}
	rows.Close()

	for _, s := range sequences {
		q := fmt.Sprintf("DROP SEQUENCE IF EXISTS %q.%q CASCADE", schema, s)
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("failed to drop sequence %s: %w", s, err)
		}
	}

	return nil
}
