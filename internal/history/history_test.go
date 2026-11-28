package history

import (
	"fmt"
	"testing"
)

func TestClassifyRelationError(t *testing.T) {
	tests := []struct {
		msg           string
		tableMissing  bool
		schemaMissing bool
	}{
		{`ERROR: relation "public.flyway_schema_history" does not exist (SQLSTATE 42P01)`, true, false},
		{`ERROR: schema "billing" does not exist (SQLSTATE 3F000)`, false, true},
		{`no such table: flyway_schema_history`, true, false},
		{`Error 1146 (42S02): Table 'db.flyway_schema_history' doesn't exist`, true, false},
		{`mssql: Invalid object name 'dbo.flyway_schema_history'.`, true, false},
		{`pq: permission denied for schema billing`, false, false},
		{`dial tcp 127.0.0.1:5432: connect: connection refused`, false, false},
	}
	for _, tt := range tests {
		tableMissing, schemaMissing := classifyRelationError(fmt.Errorf("%s", tt.msg))
		if tableMissing != tt.tableMissing || schemaMissing != tt.schemaMissing {
			t.Errorf("%s: got table=%v schema=%v, want table=%v schema=%v", tt.msg, tableMissing, schemaMissing, tt.tableMissing, tt.schemaMissing)
		}
	}
}
