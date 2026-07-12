package history

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/semay-cli/flyway/internal/dialect"
)

// HistoryRecord represents a row in the schema history table.
type HistoryRecord struct {
	InstalledRank int
	Version       *string // Nil for repeatable
	Description   string
	Type          string
	Script        string
	Checksum      string
	InstalledBy   string
	InstalledOn   time.Time
	ExecutionTime int // in milliseconds
	Success       bool
}

// Manager handles interaction with the schema history table.
type Manager struct {
	dialect dialect.Dialect
	schema  string
	table   string
}

// NewManager creates a new Manager.
func NewManager(d dialect.Dialect, schema, table string) *Manager {
	if table == "" {
		table = "flyway_schema_history"
	}
	return &Manager{
		dialect: d,
		schema:  schema,
		table:   table,
	}
}

// QuotedTable returns the fully qualified, quoted table name.
func (m *Manager) QuotedTable() string {
	return m.dialect.QuotedTable(m.schema, m.table)
}

// Rebind translates '?' placeholders to dialect-specific formats (e.g. '$1' in Postgres).
func (m *Manager) Rebind(query string) string {
	if m.dialect.Name() != "postgres" {
		return query
	}
	var sb strings.Builder
	paramIdx := 1
	for _, r := range query {
		if r == '?' {
			sb.WriteString(fmt.Sprintf("$%d", paramIdx))
			paramIdx++
		} else {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

// TableExists checks if the history table exists in the schema.
func (m *Manager) TableExists(ctx context.Context, conn *sql.Conn) (bool, error) {
	quoted := m.dialect.QuotedTable(m.schema, m.table)

	// A simple SELECT query check is dialect-safe if it fails or succeeds,
	// but querying schema metadata or doing a light query is better.
	query := fmt.Sprintf("SELECT 1 FROM %s WHERE 1=0", quoted)
	_, err := conn.ExecContext(ctx, query)
	if err != nil {
		// Table doesn't exist (usually)
		return false, nil
	}
	return true, nil
}

// CreateTable initializes the schema history table.
func (m *Manager) CreateTable(ctx context.Context, conn *sql.Conn) error {
	return m.dialect.CreateHistoryTable(ctx, conn, m.schema, m.table)
}

// GetRecords retrieves all records sorted by installed_rank.
func (m *Manager) GetRecords(ctx context.Context, conn *sql.Conn) ([]HistoryRecord, error) {
	quoted := m.dialect.QuotedTable(m.schema, m.table)
	query := fmt.Sprintf(`
SELECT installed_rank, version, description, type, script, checksum, installed_by, installed_on, execution_time, success
FROM %s
ORDER BY installed_rank ASC`, quoted)

	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query history records: %w", err)
	}
	defer rows.Close()

	var records []HistoryRecord
	for rows.Next() {
		var rec HistoryRecord
		var ver sql.NullString
		var installedOn time.Time

		err := rows.Scan(
			&rec.InstalledRank,
			&ver,
			&rec.Description,
			&rec.Type,
			&rec.Script,
			&rec.Checksum,
			&rec.InstalledBy,
			&installedOn,
			&rec.ExecutionTime,
			&rec.Success,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan history record row: %w", err)
		}

		if ver.Valid {
			rec.Version = &ver.String
		}
		rec.InstalledOn = installedOn
		records = append(records, rec)
	}
	return records, nil
}

// InsertRecord inserts a new record into the history table.
func (m *Manager) InsertRecord(ctx context.Context, conn *sql.Conn, rec HistoryRecord) error {
	quoted := m.dialect.QuotedTable(m.schema, m.table)
	query := fmt.Sprintf(`
INSERT INTO %s (installed_rank, version, description, type, script, checksum, installed_by, execution_time, success)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, quoted)

	query = m.Rebind(query)

	var ver interface{}
	if rec.Version != nil {
		ver = *rec.Version
	}

	_, err := conn.ExecContext(
		ctx,
		query,
		rec.InstalledRank,
		ver,
		rec.Description,
		rec.Type,
		rec.Script,
		rec.Checksum,
		rec.InstalledBy,
		rec.ExecutionTime,
		rec.Success,
	)
	if err != nil {
		return fmt.Errorf("failed to insert history record: %w", err)
	}
	return nil
}

// UpdateRecord updates the checksum and success status of a record by rank.
func (m *Manager) UpdateRecord(ctx context.Context, conn *sql.Conn, rank int, checksum string, success bool) error {
	quoted := m.dialect.QuotedTable(m.schema, m.table)
	query := fmt.Sprintf("UPDATE %s SET checksum = ?, success = ? WHERE installed_rank = ?", quoted)
	query = m.Rebind(query)

	_, err := conn.ExecContext(ctx, query, checksum, success, rank)
	if err != nil {
		return fmt.Errorf("failed to update history record: %w", err)
	}
	return nil
}

// DeleteRecord deletes a history record (e.g., removing a failed migration during repair).
func (m *Manager) DeleteRecord(ctx context.Context, conn *sql.Conn, rank int) error {
	quoted := m.dialect.QuotedTable(m.schema, m.table)
	query := fmt.Sprintf("DELETE FROM %s WHERE installed_rank = ?", quoted)
	query = m.Rebind(query)

	_, err := conn.ExecContext(ctx, query, rank)
	if err != nil {
		return fmt.Errorf("failed to delete history record: %w", err)
	}
	return nil
}
