package parser

import (
	"reflect"
	"testing"
)

func TestSQLParser_ReplacePlaceholders(t *testing.T) {
	placeholders := map[string]string{
		"schema": "production",
		"table":  "users",
	}
	p := NewSQLParser(placeholders, "${", "}")

	sql := "SELECT * FROM ${schema}.${table} WHERE name = '${schema}';"
	want := "SELECT * FROM production.users WHERE name = 'production';"

	got := p.ReplacePlaceholders(sql)
	if got != want {
		t.Errorf("ReplacePlaceholders() got = %q, want = %q", got, want)
	}
}

func TestSQLParser_SplitStatements(t *testing.T) {
	tests := []struct {
		name    string
		sql     string
		dialect string
		want    []string
	}{
		{
			"Basic split",
			"SELECT 1; SELECT 2;",
			"postgres",
			[]string{"SELECT 1", "SELECT 2"},
		},
		{
			"Comments stripping",
			"SELECT 1; -- comment here\nSELECT 2; /* block comment */ SELECT 3;",
			"postgres",
			[]string{"SELECT 1", "SELECT 2", "SELECT 3"},
		},
		{
			"Single quote escape",
			"INSERT INTO users (bio) VALUES ('Hello; my name is Bob'); SELECT 1;",
			"postgres",
			[]string{
				"INSERT INTO users (bio) VALUES ('Hello; my name is Bob')",
				"SELECT 1",
			},
		},
		{
			"Postgres dollar quoting empty tag",
			"CREATE FUNCTION test() RETURNS void AS $$\nBEGIN\n  INSERT INTO x VALUES (1);\nEND;\n$$ LANGUAGE plpgsql; SELECT 1;",
			"postgres",
			[]string{
				"CREATE FUNCTION test() RETURNS void AS $$\nBEGIN\n  INSERT INTO x VALUES (1);\nEND;\n$$ LANGUAGE plpgsql",
				"SELECT 1",
			},
		},
		{
			"Postgres dollar quoting named tag",
			"CREATE FUNCTION test() AS $body$\nBEGIN\n  INSERT INTO x VALUES (';');\nEND;\n$body$ LANGUAGE plpgsql;",
			"postgres",
			[]string{
				"CREATE FUNCTION test() AS $body$\nBEGIN\n  INSERT INTO x VALUES (';');\nEND;\n$body$ LANGUAGE plpgsql",
			},
		},
		{
			"MySQL Delimiter change",
			"CREATE TABLE users (id INT);\nDELIMITER //\nCREATE PROCEDURE test()\nBEGIN\n  SELECT 1;\nEND //\nDELIMITER ;\nSELECT 2;",
			"mysql",
			[]string{
				"CREATE TABLE users (id INT)",
				"CREATE PROCEDURE test()\nBEGIN\n  SELECT 1;\nEND",
				"SELECT 2",
			},
		},
		{
			"SQL Server GO delimiter",
			"CREATE TABLE users (id INT)\nGO\nINSERT INTO users VALUES (1)\ngo 2\nSELECT 1",
			"sqlserver",
			[]string{
				"CREATE TABLE users (id INT)",
				"INSERT INTO users VALUES (1)",
				"SELECT 1",
			},
		},
	}

	p := NewSQLParser(nil, "", "")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := p.SplitStatements(tt.sql, tt.dialect)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("SplitStatements() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestUnresolvedPlaceholders(t *testing.T) {
	p := NewSQLParser(map[string]string{"env": "dev"}, "${", "}")
	replaced := p.ReplacePlaceholders("CREATE TABLE t_${env} (id INT); -- ${missing_key} and ${env}")
	got := p.UnresolvedPlaceholders(replaced)
	if len(got) != 1 || got[0] != "${missing_key}" {
		t.Fatalf("got %v", got)
	}
}
