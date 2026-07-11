package dialect

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// Executor abstracts sql.DB, sql.Conn, and sql.Tx for running standard queries.
type Executor interface {
	ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
}

// Dialect contains database-specific SQL queries and commands.
type Dialect interface {
	// Name returns the identifier of the dialect.
	Name() string

	// CreateHistoryTable creates the Flyway schema history table.
	CreateHistoryTable(ctx context.Context, conn *sql.Conn, schema, table string) error

	// AcquireLock locks the database session to prevent concurrent migrations.
	AcquireLock(ctx context.Context, conn *sql.Conn, schema, table string) error

	// ReleaseLock unlocks the database session.
	ReleaseLock(ctx context.Context, conn *sql.Conn, schema, table string) error

	// CleanSchema drops all objects inside the specified schema.
	CleanSchema(ctx context.Context, conn *sql.Conn, schema string) error

	// GetCurrentSchema returns the default/current schema of the session.
	GetCurrentSchema(ctx context.Context, conn *sql.Conn) (string, error)

	// QuotedTable formats schema and table names according to dialect quote rules.
	QuotedTable(schema, table string) string
}

var dialects = make(map[string]Dialect)

// Register registers a new Dialect.
func Register(name string, d Dialect) {
	dialects[strings.ToLower(name)] = d
}

// Get retrieves a Dialect by driver/dialect name.
func Get(name string) (Dialect, error) {
	name = strings.ToLower(name)
	// Map common driver names to standard dialects
	switch name {
	case "postgres", "postgresql", "pgx", "pq":
		name = "postgres"
	case "mysql", "mariadb":
		name = "mysql"
	case "sqlite", "sqlite3":
		name = "sqlite"
	case "sqlserver", "mssql":
		name = "sqlserver"
	case "cockroach", "cockroachdb":
		name = "postgres" // CockroachDB is wire-compatible and uses same locking/table creation
	}

	d, ok := dialects[name]
	if !ok {
		return nil, fmt.Errorf("unsupported database dialect: %q", name)
	}
	return d, nil
}
