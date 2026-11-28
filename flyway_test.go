package flyway

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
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

	fw, err := New(
		DefaultConfig(),
		WithDB(db),
		WithDriver("sqlite3"),
		WithLocations("filesystem:"+tmpDir),
		WithPlaceholders(map[string]string{"env_suffix": "test"}),
		WithCleanDisabled(false),
		WithCallback(EventBeforeMigrate, cb),
		WithCallback(EventAfterMigrate, cb),
		WithCallback(EventBeforeEach, cb),
		WithCallback(EventAfterEach, cb),
		WithCallback(EventBeforeClean, cb),
		WithCallback(EventAfterClean, cb),
	)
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

func newTestDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	dir := t.TempDir()
	db, err := sql.Open("sqlite3", filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, dir
}

func openFlyway(t *testing.T, db *sql.DB, dir string, buf *bytes.Buffer, opts ...Option) *Flyway {
	t.Helper()
	all := []Option{
		WithDB(db),
		WithDriver("sqlite3"),
		WithLocations("filesystem:" + dir),
	}
	if buf != nil {
		all = append(all, WithLogger(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo}))))
	}
	all = append(all, opts...)
	fw, err := New(DefaultConfig(), all...)
	if err != nil {
		t.Fatalf("new flyway: %v", err)
	}
	return fw
}

func requireContains(t *testing.T, msg string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(msg, part) {
			t.Errorf("missing %q in:\n%s", part, msg)
		}
	}
}

func TestMigrateStatementFailureNamesScriptAndSQL(t *testing.T) {
	db, dir := newTestDB(t)
	script := "V1__boom.sql"
	body := "CREATE TABLE widgets (id INTEGER PRIMARY KEY);\nINSERT INTO does_not_exist (id) VALUES (1);\n"
	if err := os.WriteFile(filepath.Join(dir, script), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	fw := openFlyway(t, db, dir, &buf)
	ctx := context.Background()
	err := fw.Migrate(ctx)
	if err == nil {
		t.Fatal("expected migration to fail")
	}
	requireContains(t, err.Error(),
		script,
		"statement 2 of 2",
		"rolled back",
		"does_not_exist",
		"Repair",
		"INSERT INTO does_not_exist",
	)
	var me *MigrationError
	if !errors.As(err, &me) {
		t.Fatalf("error type %T, want *MigrationError", err)
	}
	if me.Script != script || me.StatementIndex != 2 || me.Version != "1" {
		t.Fatalf("error fields = %+v", me)
	}
	if !strings.Contains(buf.String(), script) || !strings.Contains(buf.String(), "migration failed") {
		t.Fatalf("stderr log did not explain the failure:\n%s", buf.String())
	}

	buf.Reset()
	err = fw.Migrate(ctx)
	if err == nil {
		t.Fatal("expected a second migrate to fail while the history row is failed")
	}
	requireContains(t, err.Error(), script, "Repair", "failed migration")

	if err := fw.Repair(ctx); err != nil {
		t.Fatalf("repair: %v", err)
	}
	err = fw.Migrate(ctx)
	if err == nil {
		t.Fatal("expected migrate after repair to fail on the same statement")
	}
	requireContains(t, err.Error(), script, "statement 2 of 2", "INSERT INTO does_not_exist", "rolled back")
}

func TestOutOfOrderIsNotSkipped(t *testing.T) {
	db, dir := newTestDB(t)
	if err := os.WriteFile(filepath.Join(dir, "V2__second.sql"), []byte("CREATE TABLE second_only (id INT);"), 0644); err != nil {
		t.Fatal(err)
	}
	fw := openFlyway(t, db, dir, nil)
	ctx := context.Background()
	if err := fw.Migrate(ctx); err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "V1__first.sql"), []byte("CREATE TABLE first_only (id INT);"), 0644); err != nil {
		t.Fatal(err)
	}
	err := fw.Migrate(ctx)
	if err == nil {
		t.Fatal("out-of-order migration was skipped and migrate succeeded")
	}
	requireContains(t, err.Error(), "V1__first.sql", "older than", "2", "OutOfOrder")

	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'first_only'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("out-of-order script was applied")
	}
}

func TestMisnamedSQLFileIsNotSkipped(t *testing.T) {
	db, dir := newTestDB(t)
	if err := os.WriteFile(filepath.Join(dir, "V1_init.sql"), []byte("CREATE TABLE skipped_name (id INT);"), 0644); err != nil {
		t.Fatal(err)
	}
	fw := openFlyway(t, db, dir, nil)
	err := fw.Migrate(context.Background())
	if err == nil {
		t.Fatal("misnamed sql file was skipped")
	}
	requireContains(t, err.Error(), "V1_init.sql", "__")

	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'skipped_name'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("misnamed script was executed")
	}
}

func TestUnresolvedPlaceholderIsNotExecuted(t *testing.T) {
	db, dir := newTestDB(t)
	if err := os.WriteFile(filepath.Join(dir, "V1__needs_placeholder.sql"), []byte("CREATE TABLE t_${missing_key} (id INT);"), 0644); err != nil {
		t.Fatal(err)
	}
	fw := openFlyway(t, db, dir, nil)
	err := fw.Migrate(context.Background())
	if err == nil {
		t.Fatal("unresolved placeholder was executed")
	}
	requireContains(t, err.Error(), "${missing_key}", "V1__needs_placeholder.sql", "not executed")

	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name != 'flyway_schema_history'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("placeholder script created %d tables", n)
	}
}

func TestEmptyLocationReportsThatNothingWasApplied(t *testing.T) {
	db, dir := newTestDB(t)
	var buf bytes.Buffer
	fw := openFlyway(t, db, dir, &buf)
	if err := fw.Migrate(context.Background()); err != nil {
		t.Fatalf("empty location: %v", err)
	}
	if !strings.Contains(buf.String(), "no migration scripts found") {
		t.Fatalf("log did not say that nothing was found:\n%s", buf.String())
	}
}
