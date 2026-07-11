package flyway

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestFlywayIntegration_SQLite(t *testing.T) {
	// Create a temp directory for migrations
	tmpDir, err := os.MkdirTemp("", "flyway_test_migrations")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// Create test migrations
	v1Content := `
CREATE TABLE users (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
INSERT INTO users (name) VALUES ('Alice');
`
	// Use placeholder ${env_suffix}
	v2Content := `
ALTER TABLE users ADD COLUMN email_${env_suffix} TEXT;
`
	// Repeatable migration: views
	rViewContent := `
CREATE VIEW IF NOT EXISTS user_names AS SELECT name FROM users;
`

	err = os.WriteFile(filepath.Join(tmpDir, "V1__init.sql"), []byte(v1Content), 0644)
	if err != nil {
		t.Fatalf("failed to write V1: %v", err)
	}
	err = os.WriteFile(filepath.Join(tmpDir, "V2__add_email.sql"), []byte(v2Content), 0644)
	if err != nil {
		t.Fatalf("failed to write V2: %v", err)
	}
	err = os.WriteFile(filepath.Join(tmpDir, "R__views.sql"), []byte(rViewContent), 0644)
	if err != nil {
		t.Fatalf("failed to write R: %v", err)
	}

	// Setup SQLite DB
	dbFile := filepath.Join(tmpDir, "test.db")
	db, err := sql.Open("sqlite3", dbFile)
	if err != nil {
		t.Fatalf("failed to open sqlite DB: %v", err)
	}
	defer db.Close()

	// Track callbacks
	callbackEvents := make(map[Event]int)
	cb := func(ctx context.Context, conn *sql.Conn, info CallbackInfo) error {
		callbackEvents[info.Event]++
		return nil
	}

	cfg := DefaultConfig()
	cfg.Driver = "sqlite3"
	cfg.DB = db
	cfg.Locations = []string{"filesystem:" + tmpDir}
	cfg.Placeholders = map[string]string{"env_suffix": "test"}
	cfg.CleanDisabled = false

	cfg.Callbacks.BeforeMigrate = append(cfg.Callbacks.BeforeMigrate, cb)
	cfg.Callbacks.AfterMigrate = append(cfg.Callbacks.AfterMigrate, cb)
	cfg.Callbacks.BeforeEach = append(cfg.Callbacks.BeforeEach, cb)
	cfg.Callbacks.AfterEach = append(cfg.Callbacks.AfterEach, cb)
	cfg.Callbacks.BeforeClean = append(cfg.Callbacks.BeforeClean, cb)
	cfg.Callbacks.AfterClean = append(cfg.Callbacks.AfterClean, cb)

	fw, err := New(cfg)
	if err != nil {
		t.Fatalf("failed to initialize Flyway: %v", err)
	}

	ctx := context.Background()

	// 1. Run Migrate
	err = fw.Migrate(ctx)
	if err != nil {
		t.Fatalf("migration run failed: %v", err)
	}

	// Verify database state
	var count int
	err = db.QueryRow("SELECT COUNT(*) FROM users").Scan(&count)
	if err != nil {
		t.Fatalf("failed to query users: %v", err)
	}
	if count != 1 {
		t.Errorf("expected 1 user, got %d", count)
	}

	// Verify placeholder was substituted
	var emailCol string
	err = db.QueryRow("SELECT name FROM pragma_table_info('users') WHERE name = 'email_test'").Scan(&emailCol)
	if err != nil {
		t.Fatalf("failed to query table columns: %v", err)
	}
	if emailCol != "email_test" {
		t.Errorf("expected column 'email_test', got %q", emailCol)
	}

	// Verify view exists
	var viewCount int
	err = db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'view' AND name = 'user_names'").Scan(&viewCount)
	if err != nil {
		t.Fatalf("failed to query view metadata: %v", err)
	}
	if viewCount != 1 {
		t.Errorf("expected 1 view 'user_names', got %d", viewCount)
	}

	// Verify callback triggers
	if callbackEvents[EventBeforeMigrate] != 1 {
		t.Errorf("expected 1 BeforeMigrate callback, got %d", callbackEvents[EventBeforeMigrate])
	}
	if callbackEvents[EventAfterMigrate] != 1 {
		t.Errorf("expected 1 AfterMigrate callback, got %d", callbackEvents[EventAfterMigrate])
	}
	// V1, V2, R__views = 3 migrations run
	if callbackEvents[EventBeforeEach] != 3 {
		t.Errorf("expected 3 BeforeEach callbacks, got %d", callbackEvents[EventBeforeEach])
	}
	if callbackEvents[EventAfterEach] != 3 {
		t.Errorf("expected 3 AfterEach callbacks, got %d", callbackEvents[EventAfterEach])
	}

	// 2. Validate
	err = fw.Validate(ctx)
	if err != nil {
		t.Fatalf("validation failed unexpectedly: %v", err)
	}

	// 3. Info
	info, err := fw.Info(ctx)
	if err != nil {
		t.Fatalf("fetching info failed: %v", err)
	}
	infoOutput := info.Print()
	foundV1 := false
	for _, s := range info.Statuses {
		if s.Script == "V1__init.sql" {
			foundV1 = true
			break
		}
	}
	if !foundV1 {
		t.Errorf("expected info to contain V1 script, got statuses:\n%v", info.Statuses)
	}
	if !strings.Contains(infoOutput, "SUCCESS") {
		t.Errorf("expected info status to be SUCCESS, got:\n%s", infoOutput)
	}

	// 4. Checksum mismatch validation failure
	// Change content of V2__add_email.sql locally with a non-comment statement
	err = os.WriteFile(filepath.Join(tmpDir, "V2__add_email.sql"), []byte(v2Content+"\nSELECT 1;"), 0644)
	if err != nil {
		t.Fatalf("failed to modify V2: %v", err)
	}

	err = fw.Validate(ctx)
	if err == nil {
		t.Fatalf("expected validation to fail after script modification, but it succeeded")
	}

	// 5. Repair
	err = fw.Repair(ctx)
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}

	// Verify validation succeeds now after repair
	err = fw.Validate(ctx)
	if err != nil {
		t.Fatalf("validation failed after repair: %v", err)
	}

	// 6. Clean
	err = fw.Clean(ctx)
	if err != nil {
		t.Fatalf("clean run failed: %v", err)
	}

	// Verify database is completely empty
	var objCount int
	err = db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE name NOT LIKE 'sqlite_%'").Scan(&objCount)
	if err != nil {
		t.Fatalf("failed to query sqlite_master after clean: %v", err)
	}
	if objCount != 0 {
		t.Errorf("expected database to be completely empty after clean, but found %d objects", objCount)
	}

	if callbackEvents[EventBeforeClean] != 1 {
		t.Errorf("expected 1 BeforeClean callback, got %d", callbackEvents[EventBeforeClean])
	}
	if callbackEvents[EventAfterClean] != 1 {
		t.Errorf("expected 1 AfterClean callback, got %d", callbackEvents[EventAfterClean])
	}
}
