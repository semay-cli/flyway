package dialect

import (
	"context"
	"database/sql"
	"fmt"
)

type MySQLDialect struct{}

func init() {
	Register("mysql", &MySQLDialect{})
}

func (d *MySQLDialect) Name() string {
	return "mysql"
}

func (d *MySQLDialect) QuotedTable(schema, table string) string {
	if schema == "" {
		return fmt.Sprintf("`%s`", table)
	}
	return fmt.Sprintf("`%s`.`%s`", schema, table)
}

func (d *MySQLDialect) CreateHistoryTable(ctx context.Context, conn *sql.Conn, schema, table string) error {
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
	success TINYINT(1) NOT NULL,
	INDEX idx_success (success)
) ENGINE=InnoDB;`, quoted)

	if _, err := conn.ExecContext(ctx, query); err != nil {
		return fmt.Errorf("failed to create mysql history table: %w", err)
	}
	return nil
}

func (d *MySQLDialect) getLockName(schema, table string) string {
	if schema == "" {
		return fmt.Sprintf("flyway_lock_%s", table)
	}
	return fmt.Sprintf("flyway_lock_%s_%s", schema, table)
}

func (d *MySQLDialect) AcquireLock(ctx context.Context, conn *sql.Conn, schema, table string) error {
	lockName := d.getLockName(schema, table)
	var result sql.NullInt64
	// Timeout is 60 seconds
	err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, 60)", lockName).Scan(&result)
	if err != nil {
		return fmt.Errorf("failed to execute mysql get_lock: %w", err)
	}
	if !result.Valid || result.Int64 != 1 {
		return fmt.Errorf("failed to acquire mysql advisory lock for %q (timeout or error)", lockName)
	}
	return nil
}

func (d *MySQLDialect) ReleaseLock(ctx context.Context, conn *sql.Conn, schema, table string) error {
	lockName := d.getLockName(schema, table)
	var result sql.NullInt64
	err := conn.QueryRowContext(ctx, "SELECT RELEASE_LOCK(?)", lockName).Scan(&result)
	if err != nil {
		return fmt.Errorf("failed to execute mysql release_lock: %w", err)
	}
	return nil
}

func (d *MySQLDialect) GetCurrentSchema(ctx context.Context, conn *sql.Conn) (string, error) {
	var schema sql.NullString
	err := conn.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&schema)
	if err != nil {
		return "", fmt.Errorf("failed to get current database: %w", err)
	}
	return schema.String, nil
}

func (d *MySQLDialect) CleanSchema(ctx context.Context, conn *sql.Conn, schema string) error {
	// Temporarily disable foreign keys for drop operations
	if _, err := conn.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS = 0"); err != nil {
		return fmt.Errorf("failed to disable foreign key checks: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS = 1")
	}()

	// 1. Drop Views
	viewsQuery := "SELECT table_name FROM information_schema.views WHERE table_schema = ?"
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
		q := fmt.Sprintf("DROP VIEW IF EXISTS `%s`.`%s` CASCADE", schema, v)
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("failed to drop view %s: %w", v, err)
		}
	}

	// 2. Drop Tables
	tablesQuery := "SELECT table_name FROM information_schema.tables WHERE table_schema = ? AND table_type = 'BASE TABLE'"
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
		q := fmt.Sprintf("DROP TABLE IF EXISTS `%s`.`%s` CASCADE", schema, t)
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("failed to drop table %s: %w", t, err)
		}
	}

	return nil
}
