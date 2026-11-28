package flyway

import (
	"fmt"
	"strings"
)

// MigrationError is a migration, validation, repair, or callback failure.
// Error() names the operation, schema, script, and cause. Use errors.As to read the fields.
type MigrationError struct {
	Op             string // migrate, validate, repair, baseline, clean, connect, callback, info
	Schema         string
	Table          string
	Version        string
	Script         string
	Reason         string
	SQL            string
	StatementIndex int // 1-based; 0 when the failure is not a single statement
	StatementCount int
	Err            error
}

func (e *MigrationError) Error() string {
	if e == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s failed", e.Op)
	if e.Schema != "" {
		fmt.Fprintf(&b, " on schema %q", e.Schema)
	}
	if e.Table != "" {
		fmt.Fprintf(&b, " (history table %q)", e.Table)
	}
	if e.Version != "" {
		fmt.Fprintf(&b, ", version %s", e.Version)
	}
	if e.Script != "" {
		fmt.Fprintf(&b, ", script %q", e.Script)
	}
	if e.StatementIndex > 0 {
		fmt.Fprintf(&b, ", statement %d of %d", e.StatementIndex, e.StatementCount)
	}
	if e.Reason != "" {
		fmt.Fprintf(&b, ": %s", e.Reason)
	}
	if e.Err != nil {
		fmt.Fprintf(&b, ": %s", e.Err.Error())
	}
	if e.SQL != "" {
		fmt.Fprintf(&b, "\nSQL:\n%s", e.SQL)
	}
	return b.String()
}

func (e *MigrationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func truncateSQL(sql string) string {
	const max = 800
	sql = strings.TrimSpace(sql)
	runes := []rune(sql)
	if len(runes) <= max {
		return sql
	}
	return string(runes[:max]) + "... (truncated)"
}

func displayVersion(v *string) string {
	if v == nil || *v == "" {
		return ""
	}
	return *v
}
