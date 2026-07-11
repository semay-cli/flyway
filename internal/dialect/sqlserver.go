package dialect

import (
	"context"
	"database/sql"
	"fmt"
)

type SQLServerDialect struct{}

func init() {
	Register("sqlserver", &SQLServerDialect{})
	Register("mssql", &SQLServerDialect{})
}

func (d *SQLServerDialect) Name() string {
	return "sqlserver"
}

func (d *SQLServerDialect) QuotedTable(schema, table string) string {
	if schema == "" {
		return fmt.Sprintf("[%s]", table)
	}
	return fmt.Sprintf("[%s].[%s]", schema, table)
}

func (d *SQLServerDialect) CreateHistoryTable(ctx context.Context, conn *sql.Conn, schema, table string) error {
	quoted := d.QuotedTable(schema, table)
	query := fmt.Sprintf(`
IF NOT EXISTS (SELECT * FROM sys.objects WHERE object_id = OBJECT_ID('%s') AND type in (N'U'))
BEGIN
	CREATE TABLE %s (
		installed_rank INT NOT NULL PRIMARY KEY,
		version VARCHAR(50),
		description VARCHAR(200) NOT NULL,
		type VARCHAR(20) NOT NULL,
		script VARCHAR(1000) NOT NULL,
		checksum VARCHAR(64),
		installed_by VARCHAR(100) NOT NULL,
		installed_on DATETIME NOT NULL DEFAULT GETDATE(),
		execution_time INT NOT NULL,
		success BIT NOT NULL
	);
END;`, quoted, quoted)

	if _, err := conn.ExecContext(ctx, query); err != nil {
		return fmt.Errorf("failed to create sqlserver history table: %w", err)
	}
	return nil
}

func (d *SQLServerDialect) getLockResourceName(schema, table string) string {
	if schema == "" {
		return fmt.Sprintf("flyway_lock_%s", table)
	}
	return fmt.Sprintf("flyway_lock_%s_%s", schema, table)
}

func (d *SQLServerDialect) AcquireLock(ctx context.Context, conn *sql.Conn, schema, table string) error {
	resource := d.getLockResourceName(schema, table)
	query := `
DECLARE @res INT;
EXEC @res = sp_getapplock @Resource = ?, @LockMode = 'Exclusive', @LockOwner = 'Session', @LockTimeout = 60000;
SELECT @res;`

	var result int
	err := conn.QueryRowContext(ctx, query, resource).Scan(&result)
	if err != nil {
		return fmt.Errorf("failed to execute sqlserver sp_getapplock: %w", err)
	}
	if result < 0 {
		return fmt.Errorf("failed to acquire sqlserver lock, sp_getapplock returned %d", result)
	}
	return nil
}

func (d *SQLServerDialect) ReleaseLock(ctx context.Context, conn *sql.Conn, schema, table string) error {
	resource := d.getLockResourceName(schema, table)
	query := "EXEC sp_releaseapplock @Resource = ?, @LockOwner = 'Session';"
	_, err := conn.ExecContext(ctx, query, resource)
	if err != nil {
		return fmt.Errorf("failed to release sqlserver lock: %w", err)
	}
	return nil
}

func (d *SQLServerDialect) GetCurrentSchema(ctx context.Context, conn *sql.Conn) (string, error) {
	var schema string
	err := conn.QueryRowContext(ctx, "SELECT SCHEMA_NAME()").Scan(&schema)
	if err != nil {
		return "", fmt.Errorf("failed to get sqlserver schema name: %w", err)
	}
	return schema, nil
}

func (d *SQLServerDialect) CleanSchema(ctx context.Context, conn *sql.Conn, schema string) error {
	if schema == "" {
		var err error
		schema, err = d.GetCurrentSchema(ctx, conn)
		if err != nil {
			return err
		}
	}

	// 1. Drop Foreign Key Constraints first
	fkQuery := `
SELECT name, OBJECT_NAME(parent_object_id) 
FROM sys.foreign_keys 
WHERE schema_id = SCHEMA_ID(?)`
	rows, err := conn.QueryContext(ctx, fkQuery, schema)
	if err != nil {
		return err
	}
	type fkInfo struct {
		name      string
		tableName string
	}
	var fks []fkInfo
	for rows.Next() {
		var name, tbl string
		if err := rows.Scan(&name, &tbl); err == nil {
			fks = append(fks, fkInfo{name: name, tableName: tbl})
		}
	}
	rows.Close()

	for _, fk := range fks {
		q := fmt.Sprintf("ALTER TABLE [%s].[%s] DROP CONSTRAINT [%s]", schema, fk.tableName, fk.name)
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("failed to drop constraint %s: %w", fk.name, err)
		}
	}

	// 2. Drop Views
	viewsQuery := "SELECT name FROM sys.views WHERE schema_id = SCHEMA_ID(?)"
	rows, err = conn.QueryContext(ctx, viewsQuery, schema)
	if err != nil {
		return err
	}
	var views []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			views = append(views, name)
		}
	}
	rows.Close()

	for _, v := range views {
		q := fmt.Sprintf("DROP VIEW [%s].[%s]", schema, v)
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("failed to drop view %s: %w", v, err)
		}
	}

	// 3. Drop Tables
	tablesQuery := "SELECT name FROM sys.tables WHERE schema_id = SCHEMA_ID(?)"
	rows, err = conn.QueryContext(ctx, tablesQuery, schema)
	if err != nil {
		return err
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			tables = append(tables, name)
		}
	}
	rows.Close()

	for _, t := range tables {
		q := fmt.Sprintf("DROP TABLE [%s].[%s]", schema, t)
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("failed to drop table %s: %w", t, err)
		}
	}

	// 4. Drop Procedures
	procQuery := "SELECT name FROM sys.procedures WHERE schema_id = SCHEMA_ID(?)"
	rows, err = conn.QueryContext(ctx, procQuery, schema)
	if err != nil {
		return err
	}
	var procs []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			procs = append(procs, name)
		}
	}
	rows.Close()

	for _, p := range procs {
		q := fmt.Sprintf("DROP PROCEDURE [%s].[%s]", schema, p)
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("failed to drop procedure %s: %w", p, err)
		}
	}

	return nil
}
