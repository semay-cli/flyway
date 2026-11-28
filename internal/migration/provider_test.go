package migration

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestParseMigrationFileName(t *testing.T) {
	tests := []struct {
		name      string
		vPrefix   string
		rPrefix   string
		uPrefix   string
		separator string
		suffix    string
		wantType  MigrationType
		wantVer   string
		wantDesc  string
		wantErr   bool
	}{
		{"V1__init.sql", "V", "R", "U", "__", ".sql", TypeVersioned, "1", "init", false},
		{"V1_2__add_users_table.sql", "V", "R", "U", "__", ".sql", TypeVersioned, "1_2", "add users table", false},
		{"R__create_views.sql", "V", "R", "U", "__", ".sql", TypeRepeatable, "", "create views", false},
		{"U1__undo_init.sql", "V", "R", "U", "__", ".sql", TypeUndo, "1", "undo init", false},
		{"V1__init.txt", "V", "R", "U", "__", ".sql", "", "", "", true}, // suffix mismatch
		{"V1_init.sql", "V", "R", "U", "__", ".sql", "", "", "", true},  // separator mismatch
		{"R1__init.sql", "V", "R", "U", "__", ".sql", "", "", "", true}, // repeatable has version
		{"X1__init.sql", "V", "R", "U", "__", ".sql", "", "", "", true}, // invalid prefix
	}

	for _, tt := range tests {
		ver, desc, mType, err := ParseMigrationFileName(tt.name, tt.vPrefix, tt.rPrefix, tt.uPrefix, tt.separator, tt.suffix)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseMigrationFileName(%q) error = %v, wantErr %v", tt.name, err, tt.wantErr)
			continue
		}
		if !tt.wantErr {
			if mType != tt.wantType {
				t.Errorf("ParseMigrationFileName(%q) got type = %v, want = %v", tt.name, mType, tt.wantType)
			}
			if desc != tt.wantDesc {
				t.Errorf("ParseMigrationFileName(%q) got desc = %q, want = %q", tt.name, desc, tt.wantDesc)
			}
			if tt.wantVer != "" {
				if ver == nil {
					t.Errorf("ParseMigrationFileName(%q) expected version %s, got nil", tt.name, tt.wantVer)
				} else if ver.String() != tt.wantVer {
					t.Errorf("ParseMigrationFileName(%q) got version = %q, want = %q", tt.name, ver.String(), tt.wantVer)
				}
			} else {
				if ver != nil {
					t.Errorf("ParseMigrationFileName(%q) expected version nil, got %v", tt.name, ver)
				}
			}
		}
	}
}

func TestNormalizeSQLForChecksum(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{
			"SELECT * FROM users;",
			"SELECT * FROM users;",
		},
		{
			"SELECT *  FROM   users;\n-- this is a comment\nSELECT 1;",
			"SELECT * FROM users; SELECT 1;",
		},
		{
			"SELECT /* block comment */ 1 FROM users;",
			"SELECT 1 FROM users;",
		},
		{
			"SELECT 'some   string' FROM users; -- comment",
			"SELECT 'some   string' FROM users;",
		},
		{
			"SELECT # mysql comment\n1;",
			"SELECT 1;",
		},
	}

	for _, tt := range tests {
		got := NormalizeSQLForChecksum(tt.input)
		if got != tt.want {
			t.Errorf("NormalizeSQLForChecksum(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestFileProvider_GetMigrations(t *testing.T) {
	fsys := fstest.MapFS{
		"migrations/V1__init.sql": &fstest.MapFile{
			Data: []byte("CREATE TABLE users (id INT);"),
		},
		"migrations/V2__add_email.sql": &fstest.MapFile{
			Data: []byte("ALTER TABLE users ADD COLUMN email VARCHAR(255);"),
		},
		"migrations/R__views.sql": &fstest.MapFile{
			Data: []byte("CREATE VIEW user_emails AS SELECT id, email FROM users;"),
		},
		"migrations/U1__undo_init.sql": &fstest.MapFile{
			Data: []byte("DROP TABLE users;"),
		},
	}

	provider := NewFileProvider([]string{"embed:migrations"}, fsys)
	migs, err := provider.GetMigrations()
	if err != nil {
		t.Fatalf("GetMigrations failed: %v", err)
	}

	// Should be sorted: V1, V2, R__views, U1 (sorted by type, then version, then script name)
	// Actually: TypeVersioned first (V1, V2), then non-versioned (R__views, U1) sorted alphabetically.
	if len(migs) != 4 {
		t.Fatalf("expected 4 migrations, got %d", len(migs))
	}

	if migs[0].Script != "V1__init.sql" {
		t.Errorf("expected mig[0] to be V1__init.sql, got %s", migs[0].Script)
	}
	if migs[1].Script != "V2__add_email.sql" {
		t.Errorf("expected mig[1] to be V2__add_email.sql, got %s", migs[1].Script)
	}
	// alphabetical check for rest
	if migs[2].Script != "R__views.sql" && migs[3].Script != "R__views.sql" {
		t.Errorf("expected R__views.sql in results")
	}
}

func TestFileProvider_RejectsMisnamedSQL(t *testing.T) {
	fsys := fstest.MapFS{
		"migrations/V1_init.sql": &fstest.MapFile{Data: []byte("SELECT 1;")},
		"migrations/notes.txt":   &fstest.MapFile{Data: []byte("not sql")},
	}
	provider := NewFileProvider([]string{"embed:migrations"}, fsys)
	_, err := provider.GetMigrations()
	if err == nil {
		t.Fatal("expected misnamed sql file to fail discovery")
	}
	if !strings.Contains(err.Error(), "V1_init.sql") || !strings.Contains(err.Error(), "__") {
		t.Fatalf("error = %v", err)
	}
}
