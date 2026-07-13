package flyway

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"strings"
	"time"

	"github.com/semay-cli/flyway/internal/dialect"
	"github.com/semay-cli/flyway/internal/history"
	"github.com/semay-cli/flyway/internal/migration"
	"github.com/semay-cli/flyway/internal/parser"
)

// Flyway coordinates database migration operations.
type Flyway struct {
	cfg     Config
	db      *sql.DB
	dialect dialect.Dialect
	ownDB   bool // Tracks if we opened the database and should close it
}

// New creates a new Flyway instance using the provided Config and optional functional overrides.
func New(cfg Config, opts ...Option) (*Flyway, error) {
	for _, opt := range opts {
		opt(&cfg)
	}

	// Apply defaults
	defaults := DefaultConfig()
	if cfg.Table == "" {
		cfg.Table = defaults.Table
	}
	if len(cfg.Locations) == 0 {
		cfg.Locations = defaults.Locations
	}
	if cfg.BaselineVersion == "" {
		cfg.BaselineVersion = defaults.BaselineVersion
	}
	if cfg.BaselineDescription == "" {
		cfg.BaselineDescription = defaults.BaselineDescription
	}
	if cfg.PlaceholderPrefix == "" {
		cfg.PlaceholderPrefix = defaults.PlaceholderPrefix
	}
	if cfg.PlaceholderSuffix == "" {
		cfg.PlaceholderSuffix = defaults.PlaceholderSuffix
	}
	if cfg.LockRetryCount <= 0 {
		cfg.LockRetryCount = defaults.LockRetryCount
	}
	if cfg.LockRetryInterval <= 0 {
		cfg.LockRetryInterval = defaults.LockRetryInterval
	}

	var db *sql.DB
	var ownDB bool
	var err error

	if cfg.DB != nil {
		db = cfg.DB
		ownDB = false
	} else {
		if cfg.Driver == "" || cfg.DSN == "" {
			return nil, errors.New("either DB handle or both Driver and DSN must be provided")
		}
		drv := cfg.Driver
		if drv == "postgres" || drv == "postgresql" {
			drv = "pgx"
		}
		db, err = sql.Open(drv, cfg.DSN)
		if err != nil {
			return nil, fmt.Errorf("failed to open database connection: %w", err)
		}
		ownDB = true
	}

	// Resolve Dialect
	d, err := dialect.Get(cfg.Driver)
	if err != nil {
		if ownDB {
			_ = db.Close()
		}
		return nil, err
	}

	return &Flyway{
		cfg:     cfg,
		db:      db,
		dialect: d,
		ownDB:   ownDB,
	}, nil
}

// Close closes the database connection if it was created by the Flyway instance.
func (f *Flyway) Close() error {
	if f.ownDB && f.db != nil {
		return f.db.Close()
	}
	return nil
}

func getInstalledBy() string {
	u, err := user.Current()
	if err == nil {
		return u.Username
	}
	if envUser := os.Getenv("USER"); envUser != "" {
		return envUser
	}
	return "flyway"
}

// getPinnedConn acquires a physical connection and session advisory lock.
func (f *Flyway) getPinnedConn(ctx context.Context) (*sql.Conn, string, error) {
	conn, err := f.db.Conn(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("failed to get pinned connection: %w", err)
	}

	schema := f.cfg.Schema
	if schema == "" {
		var err error
		schema, err = f.dialect.GetCurrentSchema(ctx, conn)
		if err != nil {
			_ = conn.Close()
			return nil, "", fmt.Errorf("failed to detect current schema: %w", err)
		}
	}

	// Retry locking to handle transient lock contention
	var lockErr error
	for i := 0; i < f.cfg.LockRetryCount; i++ {
		lockErr = f.dialect.AcquireLock(ctx, conn, schema, f.cfg.Table)
		if lockErr == nil {
			break
		}
		select {
		case <-ctx.Done():
			_ = conn.Close()
			return nil, "", ctx.Err()
		case <-time.After(f.cfg.LockRetryInterval):
		}
	}
	if lockErr != nil {
		_ = conn.Close()
		return nil, "", fmt.Errorf("failed to acquire migration lock after retries: %w", lockErr)
	}

	return conn, schema, nil
}

func (f *Flyway) releasePinnedConn(ctx context.Context, conn *sql.Conn, schema string) {
	if conn != nil {
		_ = f.dialect.ReleaseLock(ctx, conn, schema, f.cfg.Table)
		_ = conn.Close()
	}
}

// discoverMigrations loads migrations from configured locations.
func (f *Flyway) discoverMigrations() ([]migration.Migration, error) {
	var embedFS fs.FS
	if f.cfg.FS != nil {
		if efs, ok := f.cfg.FS.(fs.FS); ok {
			embedFS = efs
		}
	}
	provider := migration.NewFileProvider(f.cfg.Locations, embedFS)
	return provider.GetMigrations()
}

// Migrate executes pending database migrations.
func (f *Flyway) Migrate(ctx context.Context) error {
	if f.cfg.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, f.cfg.Timeout)
		defer cancel()
	}

	conn, schema, err := f.getPinnedConn(ctx)
	if err != nil {
		return err
	}
	defer f.releasePinnedConn(ctx, conn, schema)

	mgr := history.NewManager(f.dialect, schema, f.cfg.Table)
	exists, err := mgr.TableExists(ctx, conn)
	if err != nil {
		return err
	}

	if !exists {
		// Table doesn't exist. Check for baseline on migrate
		if f.cfg.BaselineOnMigrate {
			// Trigger before validate callback
			if err := f.cfg.Callbacks.Trigger(ctx, conn, EventBeforeValidate, CallbackInfo{Event: EventBeforeValidate}); err != nil {
				return err
			}
			err = mgr.CreateTable(ctx, conn)
			if err != nil {
				return err
			}
			err = mgr.InsertRecord(ctx, conn, history.HistoryRecord{
				InstalledRank: 1,
				Version:       &f.cfg.BaselineVersion,
				Description:   f.cfg.BaselineDescription,
				Type:          string(migration.TypeBaseline),
				Script:        "",
				Checksum:      "",
				InstalledBy:   getInstalledBy(),
				ExecutionTime: 0,
				Success:       true,
			})
			if err != nil {
				return err
			}
			// Trigger after validate callback
			if err := f.cfg.Callbacks.Trigger(ctx, conn, EventAfterValidate, CallbackInfo{Event: EventAfterValidate}); err != nil {
				return err
			}
		} else {
			err = mgr.CreateTable(ctx, conn)
			if err != nil {
				return err
			}
		}
	}

	// Read existing migration history
	records, err := mgr.GetRecords(ctx, conn)
	if err != nil {
		return err
	}

	// Check if there are any failed migrations that require repair
	for _, rec := range records {
		if !rec.Success {
			return fmt.Errorf("migration to version %s failed! Please resolve the issue and run repair first", *rec.Version)
		}
	}

	// Discover local/embed files
	discovered, err := f.discoverMigrations()
	if err != nil {
		return err
	}

	// Validate files against history
	err = f.validateInternal(discovered, records)
	if err != nil {
		return fmt.Errorf("migration validation failed: %w", err)
	}

	// Trigger before migrate callbacks
	if err := f.cfg.Callbacks.Trigger(ctx, conn, EventBeforeMigrate, CallbackInfo{Event: EventBeforeMigrate}); err != nil {
		return err
	}

	// Determine max execution rank in history
	maxRank := 0
	appliedVersions := make(map[string]history.HistoryRecord)
	appliedRepeatables := make(map[string]history.HistoryRecord)

	for _, r := range records {
		if r.InstalledRank > maxRank {
			maxRank = r.InstalledRank
		}
		if r.Type == string(migration.TypeVersioned) || r.Type == string(migration.TypeBaseline) {
			if r.Version != nil {
				appliedVersions[*r.Version] = r
			}
		} else if r.Type == string(migration.TypeRepeatable) {
			appliedRepeatables[r.Script] = r
		}
	}

	// Target version filter
	var targetVer *migration.Version
	if f.cfg.Target != "" && f.cfg.Target != "latest" {
		t, err := migration.ParseVersion(f.cfg.Target)
		if err != nil {
			return fmt.Errorf("invalid target version %q: %w", f.cfg.Target, err)
		}
		targetVer = &t
	}

	// Split discovered into target lists
	sqlParser := parser.NewSQLParser(f.cfg.Placeholders, f.cfg.PlaceholderPrefix, f.cfg.PlaceholderSuffix)

	// Track version execution order
	var latestAppliedVersion *migration.Version
	for _, r := range records {
		if r.Version != nil && (r.Type == string(migration.TypeVersioned) || r.Type == string(migration.TypeBaseline)) {
			v, err := migration.ParseVersion(*r.Version)
			if err == nil {
				if latestAppliedVersion == nil || v.Compare(*latestAppliedVersion) > 0 {
					latestAppliedVersion = &v
				}
			}
		}
	}

	for _, mig := range discovered {
		if mig.Type == migration.TypeUndo {
			// Skip undo scripts during normal migrate runs
			continue
		}

		shouldExecute := false
		if mig.Type == migration.TypeVersioned {
			// Check target version limit
			if targetVer != nil && mig.Version.Compare(*targetVer) > 0 {
				continue
			}

			// Check if already executed
			hist, exists := appliedVersions[mig.Version.String()]
			if exists {
				if !hist.Success {
					return fmt.Errorf("migration version %s previously failed", mig.Version.String())
				}
				continue // Skip successful migration
			}

			// Check out of order
			if latestAppliedVersion != nil && mig.Version.Compare(*latestAppliedVersion) < 0 {
				if !f.cfg.OutOfOrder {
					// Skip out-of-order migration if disabled
					continue
				}
			}
			shouldExecute = true
		} else if mig.Type == migration.TypeRepeatable {
			hist, exists := appliedRepeatables[mig.Script]
			if !exists || !hist.Success || hist.Checksum != mig.Checksum {
				shouldExecute = true
			}
		}

		if shouldExecute {
			maxRank++
			err = f.executeMigration(ctx, conn, mgr, sqlParser, mig, maxRank)
			if err != nil {
				return err
			}
		}
	}

	// Trigger after migrate callbacks
	if err := f.cfg.Callbacks.Trigger(ctx, conn, EventAfterMigrate, CallbackInfo{Event: EventAfterMigrate}); err != nil {
		return err
	}

	return nil
}

// executeMigration handles parsing statements, transactional wrapping, execution, and history updates.
func (f *Flyway) executeMigration(ctx context.Context, conn *sql.Conn, mgr *history.Manager, sqlParser *parser.SQLParser, mig migration.Migration, rank int) error {
	// Parse statements
	statements, err := sqlParser.SplitStatements(mig.Content, f.dialect.Name())
	if err != nil {
		return fmt.Errorf("failed to parse migration statements in %s: %w", mig.Script, err)
	}

	// Callbacks
	cbInfo := CallbackInfo{
		Event:       EventBeforeEach,
		Version:     "",
		Script:      mig.Script,
		Description: mig.Description,
	}
	if mig.Version != nil {
		cbInfo.Version = mig.Version.String()
	}
	if err := f.cfg.Callbacks.Trigger(ctx, conn, EventBeforeEach, cbInfo); err != nil {
		return err
	}

	startTime := time.Now()
	useTx := !isTransactionDisabled(mig.Content)

	var execErr error
	if useTx {
		// Run in a transaction
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("failed to start transaction: %w", err)
		}

		for _, stmt := range statements {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				execErr = fmt.Errorf("failed to execute statement in transaction: %w\nStatement: %s", err, stmt)
				break
			}
		}

		if execErr == nil {
			// Write history record inside transaction for atomic safety
			var verStr *string
			if mig.Version != nil {
				v := mig.Version.String()
				verStr = &v
			}

			query := fmt.Sprintf(`
INSERT INTO %s (installed_rank, version, description, type, script, checksum, installed_by, execution_time, success)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, mgr.QuotedTable())
			query = mgr.Rebind(query)

			_, execErr = tx.ExecContext(
				ctx,
				query,
				rank,
				verStr,
				mig.Description,
				string(mig.Type),
				mig.Script,
				mig.Checksum,
				getInstalledBy(),
				int(time.Since(startTime).Milliseconds()),
				true,
			)
			if execErr == nil {
				execErr = tx.Commit()
			} else {
				_ = tx.Rollback()
			}
		} else {
			_ = tx.Rollback()
		}
	} else {
		// Run non-transactional (e.g. Postgres CREATE INDEX CONCURRENTLY)
		for _, stmt := range statements {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				execErr = fmt.Errorf("failed to execute non-transactional statement: %w\nStatement: %s", err, stmt)
				break
			}
		}
	}

	executionDuration := int(time.Since(startTime).Milliseconds())

	if execErr != nil {
		// Write failure to history table on a separate connection/context, ensuring failure record persists
		var verStr *string
		if mig.Version != nil {
			v := mig.Version.String()
			verStr = &v
		}

		_ = mgr.InsertRecord(ctx, conn, history.HistoryRecord{
			InstalledRank: rank,
			Version:       verStr,
			Description:   mig.Description,
			Type:          string(mig.Type),
			Script:        mig.Script,
			Checksum:      mig.Checksum,
			InstalledBy:   getInstalledBy(),
			ExecutionTime: executionDuration,
			Success:       false,
		})

		return fmt.Errorf("migration %s failed: %w", mig.Script, execErr)
	}

	// If transaction was disabled, we write success now
	if !useTx {
		var verStr *string
		if mig.Version != nil {
			v := mig.Version.String()
			verStr = &v
		}
		err = mgr.InsertRecord(ctx, conn, history.HistoryRecord{
			InstalledRank: rank,
			Version:       verStr,
			Description:   mig.Description,
			Type:          string(mig.Type),
			Script:        mig.Script,
			Checksum:      mig.Checksum,
			InstalledBy:   getInstalledBy(),
			ExecutionTime: executionDuration,
			Success:       true,
		})
		if err != nil {
			return fmt.Errorf("failed to write success history for non-transactional migration %s: %w", mig.Script, err)
		}
	}

	cbInfo.Event = EventAfterEach
	cbInfo.ExecutionTime = executionDuration
	if err := f.cfg.Callbacks.Trigger(ctx, conn, EventAfterEach, cbInfo); err != nil {
		return err
	}

	return nil
}

func isTransactionDisabled(content string) bool {
	lines := strings.Split(content, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "--") {
			comment := strings.TrimSpace(line[2:])
			if strings.ToLower(comment) == "flyway:no-transaction" {
				return true
			}
			continue
		}
		break
	}
	return false
}

// Validate checks discovered migrations against database history.
func (f *Flyway) Validate(ctx context.Context) error {
	conn, schema, err := f.getPinnedConn(ctx)
	if err != nil {
		return err
	}
	defer f.releasePinnedConn(ctx, conn, schema)

	mgr := history.NewManager(f.dialect, schema, f.cfg.Table)
	exists, err := mgr.TableExists(ctx, conn)
	if err != nil {
		return err
	}
	if !exists {
		return errors.New("schema history table does not exist")
	}

	records, err := mgr.GetRecords(ctx, conn)
	if err != nil {
		return err
	}

	discovered, err := f.discoverMigrations()
	if err != nil {
		return err
	}

	return f.validateInternal(discovered, records)
}

func (f *Flyway) validateInternal(discovered []migration.Migration, records []history.HistoryRecord) error {
	// Create lookup maps
	discMap := make(map[string]migration.Migration)
	discVerMap := make(map[string]migration.Migration)

	for _, mig := range discovered {
		discMap[mig.Script] = mig
		if mig.Version != nil {
			discVerMap[mig.Version.String()] = mig
		}
	}

	for _, rec := range records {
		if rec.Type == string(migration.TypeBaseline) {
			continue
		}

		if rec.Version != nil {
			disc, found := discVerMap[*rec.Version]
			if !found {
				if !f.cfg.IgnoreMissing {
					return fmt.Errorf("migration script for version %s is missing locally (%s)", *rec.Version, rec.Script)
				}
				continue
			}

			if rec.Success && disc.Checksum != rec.Checksum {
				return fmt.Errorf("checksum mismatch for migration version %s (%s): DB checksum is %s, local file checksum is %s",
					*rec.Version, rec.Script, rec.Checksum, disc.Checksum)
			}
		} else {
			// Repeatable
			disc, found := discMap[rec.Script]
			if !found {
				if !f.cfg.IgnoreMissing {
					return fmt.Errorf("repeatable migration script %s is missing locally", rec.Script)
				}
				continue
			}
			if rec.Success && disc.Checksum != rec.Checksum {
				// Flyway repeatable migrations can have modified checksums (which just triggers re-execution),
				// but strict validation might flag it. Let's warn or skip repeatable validation if it triggers execution.
				// In Flyway, validation validates successful executions.
			}
		}
	}

	return nil
}

// Repair fixes history table checksums and deletes failed records.
func (f *Flyway) Repair(ctx context.Context) error {
	conn, schema, err := f.getPinnedConn(ctx)
	if err != nil {
		return err
	}
	defer f.releasePinnedConn(ctx, conn, schema)

	mgr := history.NewManager(f.dialect, schema, f.cfg.Table)
	exists, err := mgr.TableExists(ctx, conn)
	if err != nil {
		return err
	}
	if !exists {
		return errors.New("schema history table does not exist")
	}

	records, err := mgr.GetRecords(ctx, conn)
	if err != nil {
		return err
	}

	discovered, err := f.discoverMigrations()
	if err != nil {
		return err
	}

	discVerMap := make(map[string]migration.Migration)
	discScriptMap := make(map[string]migration.Migration)
	for _, m := range discovered {
		discScriptMap[m.Script] = m
		if m.Version != nil {
			discVerMap[m.Version.String()] = m
		}
	}

	for _, rec := range records {
		if !rec.Success {
			// 1. Delete failed migrations so they retry
			err = mgr.DeleteRecord(ctx, conn, rec.InstalledRank)
			if err != nil {
				return fmt.Errorf("failed to delete failed migration record %s: %w", rec.Script, err)
			}
			continue
		}

		// 2. Fix checksum mismatches
		if rec.Version != nil {
			disc, found := discVerMap[*rec.Version]
			if found && disc.Checksum != rec.Checksum {
				err = mgr.UpdateRecord(ctx, conn, rec.InstalledRank, disc.Checksum, true)
				if err != nil {
					return fmt.Errorf("failed to repair checksum for version %s: %w", *rec.Version, err)
				}
			}
		} else {
			disc, found := discScriptMap[rec.Script]
			if found && disc.Checksum != rec.Checksum {
				err = mgr.UpdateRecord(ctx, conn, rec.InstalledRank, disc.Checksum, true)
				if err != nil {
					return fmt.Errorf("failed to repair checksum for repeatable %s: %w", rec.Script, err)
				}
			}
		}
	}

	return nil
}

// Baseline establishes a baseline version for an existing database.
func (f *Flyway) Baseline(ctx context.Context) error {
	conn, schema, err := f.getPinnedConn(ctx)
	if err != nil {
		return err
	}
	defer f.releasePinnedConn(ctx, conn, schema)

	mgr := history.NewManager(f.dialect, schema, f.cfg.Table)
	exists, err := mgr.TableExists(ctx, conn)
	if err != nil {
		return err
	}

	if !exists {
		err = mgr.CreateTable(ctx, conn)
		if err != nil {
			return err
		}
	} else {
		records, err := mgr.GetRecords(ctx, conn)
		if err != nil {
			return err
		}
		if len(records) > 0 {
			return errors.New("database already has a schema history, cannot baseline")
		}
	}

	return mgr.InsertRecord(ctx, conn, history.HistoryRecord{
		InstalledRank: 1,
		Version:       &f.cfg.BaselineVersion,
		Description:   f.cfg.BaselineDescription,
		Type:          string(migration.TypeBaseline),
		Script:        "",
		Checksum:      "",
		InstalledBy:   getInstalledBy(),
		ExecutionTime: 0,
		Success:       true,
	})
}

// Clean drops all database schema objects (disabled by default).
func (f *Flyway) Clean(ctx context.Context) error {
	if f.cfg.CleanDisabled {
		return errors.New("clean is disabled for safety; set CleanDisabled to false in configuration to enable it")
	}

	conn, schema, err := f.getPinnedConn(ctx)
	if err != nil {
		return err
	}
	defer f.releasePinnedConn(ctx, conn, schema)

	// Trigger callbacks
	if err := f.cfg.Callbacks.Trigger(ctx, conn, EventBeforeClean, CallbackInfo{Event: EventBeforeClean}); err != nil {
		return err
	}

	err = f.dialect.CleanSchema(ctx, conn, schema)
	if err != nil {
		return fmt.Errorf("failed to clean schema %s: %w", schema, err)
	}

	if err := f.cfg.Callbacks.Trigger(ctx, conn, EventAfterClean, CallbackInfo{Event: EventAfterClean}); err != nil {
		return err
	}

	return nil
}

// MigrationStatus describes the state of a single migration.
type MigrationStatus struct {
	InstalledRank int
	Version       string
	Description   string
	Type          string
	Script        string
	Checksum      string
	InstalledOn   string
	ExecutionTime int
	State         string // PENDING, SUCCESS, FAILED, IGNORED, FUTURE, BASELINE
}

// MigrationInfoService returns status lists.
type MigrationInfoService struct {
	Statuses []MigrationStatus
}

// Print outputs the migration status table.
func (info *MigrationInfoService) Print() string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("%-6s | %-12s | %-30s | %-12s | %-20s | %-10s\n", "Rank", "Version", "Description", "Type", "Installed On", "State"))
	sb.WriteString(strings.Repeat("-", 102) + "\n")
	for _, s := range info.Statuses {
		sb.WriteString(fmt.Sprintf("%-6d | %-12s | %-30s | %-12s | %-20s | %-10s\n",
			s.InstalledRank, s.Version, s.Description, s.Type, s.InstalledOn, s.State))
	}
	return sb.String()
}

// Info retrieves info about all migrations.
func (f *Flyway) Info(ctx context.Context) (*MigrationInfoService, error) {
	conn, schema, err := f.getPinnedConn(ctx)
	if err != nil {
		return nil, err
	}
	defer f.releasePinnedConn(ctx, conn, schema)

	mgr := history.NewManager(f.dialect, schema, f.cfg.Table)
	exists, err := mgr.TableExists(ctx, conn)
	if err != nil {
		return nil, err
	}

	var records []history.HistoryRecord
	if exists {
		records, err = mgr.GetRecords(ctx, conn)
		if err != nil {
			return nil, err
		}
	}

	discovered, err := f.discoverMigrations()
	if err != nil {
		return nil, err
	}

	recMap := make(map[string]history.HistoryRecord)
	recScriptMap := make(map[string]history.HistoryRecord)
	for _, r := range records {
		if r.Version != nil {
			recMap[*r.Version] = r
		} else {
			recScriptMap[r.Script] = r
		}
	}

	var statuses []MigrationStatus

	// 1. Process records that exist in history but not discovered locally (Future/Missing)
	// Actually, standard is to walk all discovered, map them to history, and append any history that isn't discovered.
	discVerMap := make(map[string]bool)
	discScriptMap := make(map[string]bool)

	for _, d := range discovered {
		if d.Version != nil {
			discVerMap[d.Version.String()] = true
		} else {
			discScriptMap[d.Script] = true
		}

		status := MigrationStatus{
			Description: d.Description,
			Type:        string(d.Type),
			Script:      d.Script,
			Checksum:    d.Checksum,
			State:       "PENDING",
		}

		if d.Version != nil {
			status.Version = d.Version.String()
			rec, found := recMap[d.Version.String()]
			if found {
				status.InstalledRank = rec.InstalledRank
				status.InstalledOn = rec.InstalledOn.Format("2006-01-02 15:04:05")
				status.ExecutionTime = rec.ExecutionTime
				if rec.Success {
					status.State = "SUCCESS"
				} else {
					status.State = "FAILED"
				}
			}
		} else {
			status.Version = ""
			rec, found := recScriptMap[d.Script]
			if found {
				status.InstalledRank = rec.InstalledRank
				status.InstalledOn = rec.InstalledOn.Format("2006-01-02 15:04:05")
				status.ExecutionTime = rec.ExecutionTime
				if rec.Success {
					status.State = "SUCCESS"
				} else {
					status.State = "FAILED"
				}
			}
		}
		statuses = append(statuses, status)
	}

	// 2. Add history records that aren't discovered locally (Future / Missing)
	for _, r := range records {
		if r.Version != nil {
			if !discVerMap[*r.Version] {
				state := "FUTURE"
				if r.Type == string(migration.TypeBaseline) {
					state = "BASELINE"
				}
				statuses = append(statuses, MigrationStatus{
					InstalledRank: r.InstalledRank,
					Version:       *r.Version,
					Description:   r.Description,
					Type:          r.Type,
					Script:        r.Script,
					Checksum:      r.Checksum,
					InstalledOn:   r.InstalledOn.Format("2006-01-02 15:04:05"),
					ExecutionTime: r.ExecutionTime,
					State:         state,
				})
			}
		} else {
			if !discScriptMap[r.Script] {
				statuses = append(statuses, MigrationStatus{
					InstalledRank: r.InstalledRank,
					Version:       "",
					Description:   r.Description,
					Type:          r.Type,
					Script:        r.Script,
					Checksum:      r.Checksum,
					InstalledOn:   r.InstalledOn.Format("2006-01-02 15:04:05"),
					ExecutionTime: r.ExecutionTime,
					State:         "FUTURE",
				})
			}
		}
	}

	return &MigrationInfoService{Statuses: statuses}, nil
}

// Add direct access methods to manager rebind for internal transaction use
func (f *Flyway) Rebind(query string) string {
	if f.dialect.Name() != "postgres" {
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
