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
	log     Logger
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

	lg := cfg.Logger
	if lg == nil {
		lg = newDefaultLogger()
	}

	return &Flyway{
		cfg:     cfg,
		db:      db,
		dialect: d,
		log:     lg,
		ownDB:   ownDB,
	}, nil
}

// fail logs a migration failure and returns it. The log line is written even when the caller drops the error.
func (f *Flyway) fail(me *MigrationError) error {
	if me.Table == "" {
		me.Table = f.cfg.Table
	}
	if f.log != nil {
		args := []any{"op", me.Op, "reason", me.Reason}
		if me.Schema != "" {
			args = append(args, "schema", me.Schema)
		}
		if me.Table != "" {
			args = append(args, "table", me.Table)
		}
		if me.Version != "" {
			args = append(args, "version", me.Version)
		}
		if me.Script != "" {
			args = append(args, "script", me.Script)
		}
		if me.StatementIndex > 0 {
			args = append(args, "statement", me.StatementIndex, "statements", me.StatementCount)
		}
		if me.Err != nil {
			args = append(args, "error", me.Err)
		}
		if me.SQL != "" {
			args = append(args, "sql", me.SQL)
		}
		f.log.Error("migration failed", args...)
	}
	return me
}

func (f *Flyway) trigger(ctx context.Context, conn *sql.Conn, event Event, info CallbackInfo, schema string) error {
	if err := f.cfg.Callbacks.Trigger(ctx, conn, event, info); err != nil {
		reason := fmt.Sprintf("callback %q returned an error and stopped the migration. No later script ran", event)
		if event == EventAfterEach || event == EventAfterMigrate || event == EventAfterValidate || event == EventAfterClean {
			reason = fmt.Sprintf("callback %q returned an error after the work had already been applied. The history row was kept", event)
		}
		return f.fail(&MigrationError{
			Op:      "callback",
			Schema:  schema,
			Version: info.Version,
			Script:  info.Script,
			Reason:  reason,
			Err:     err,
		})
	}
	return nil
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
		return nil, "", f.fail(&MigrationError{
			Op:     "connect",
			Reason: fmt.Sprintf("could not take a connection from the pool (driver %s). No migration ran", f.dialect.Name()),
			Err:    err,
		})
	}

	schema := f.cfg.Schema
	if schema == "" {
		var err error
		schema, err = f.dialect.GetCurrentSchema(ctx, conn)
		if err != nil {
			_ = conn.Close()
			return nil, "", f.fail(&MigrationError{
				Op:     "connect",
				Reason: fmt.Sprintf("could not detect the current schema (driver %s). Set WithSchema explicitly. No migration ran", f.dialect.Name()),
				Err:    err,
			})
		}
	}

	// Retry locking to handle transient lock contention
	var lockErr error
	for i := 0; i < f.cfg.LockRetryCount; i++ {
		lockErr = f.dialect.AcquireLock(ctx, conn, schema, f.cfg.Table)
		if lockErr == nil {
			break
		}
		if f.log != nil {
			f.log.Warn("migration lock not acquired; retrying",
				"schema", schema,
				"table", f.cfg.Table,
				"attempt", i+1,
				"attempts", f.cfg.LockRetryCount,
				"error", lockErr,
			)
		}
		select {
		case <-ctx.Done():
			_ = conn.Close()
			return nil, "", f.fail(&MigrationError{
				Op:     "migrate",
				Schema: schema,
				Reason: fmt.Sprintf("stopped waiting for the migration lock on schema %q table %q", schema, f.cfg.Table),
				Err:    ctx.Err(),
			})
		case <-time.After(f.cfg.LockRetryInterval):
		}
	}
	if lockErr != nil {
		_ = conn.Close()
		return nil, "", f.fail(&MigrationError{
			Op:     "migrate",
			Schema: schema,
			Reason: fmt.Sprintf("could not acquire the migration lock on schema %q table %q after %d attempts (%s apart). Another migrate may be running", schema, f.cfg.Table, f.cfg.LockRetryCount, f.cfg.LockRetryInterval),
			Err:    lockErr,
		})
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

	target := f.cfg.Target
	if target == "" {
		target = "latest"
	}
	if f.log != nil {
		f.log.Info("starting migrate",
			"driver", f.dialect.Name(),
			"schema", schema,
			"table", f.cfg.Table,
			"locations", strings.Join(f.cfg.Locations, ", "),
			"target", target,
			"out_of_order", f.cfg.OutOfOrder,
		)
	}

	mgr := history.NewManager(f.dialect, schema, f.cfg.Table)
	exists, err := mgr.TableExists(ctx, conn)
	if err != nil {
		return f.fail(&MigrationError{
			Op:     "migrate",
			Schema: schema,
			Reason: "could not read the schema history table. No migration ran",
			Err:    err,
		})
	}

	if !exists {
		if f.log != nil {
			f.log.Info("history table is missing; creating it", "schema", schema, "table", mgr.QuotedTable())
		}
		// Table doesn't exist. Check for baseline on migrate
		if f.cfg.BaselineOnMigrate {
			// Trigger before validate callback
			if err := f.trigger(ctx, conn, EventBeforeValidate, CallbackInfo{Event: EventBeforeValidate}, schema); err != nil {
				return err
			}
			err = mgr.CreateTable(ctx, conn)
			if err != nil {
				return f.fail(&MigrationError{
					Op:      "migrate",
					Schema:  schema,
					Version: f.cfg.BaselineVersion,
					Reason:  fmt.Sprintf("could not create history table %s while baselining", mgr.QuotedTable()),
					Err:     err,
				})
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
				return f.fail(&MigrationError{
					Op:      "migrate",
					Schema:  schema,
					Version: f.cfg.BaselineVersion,
					Reason:  fmt.Sprintf("could not insert the baseline row into %s. The history table may now exist without a baseline", mgr.QuotedTable()),
					Err:     err,
				})
			}
			// Trigger after validate callback
			if err := f.trigger(ctx, conn, EventAfterValidate, CallbackInfo{Event: EventAfterValidate}, schema); err != nil {
				return err
			}
		} else {
			err = mgr.CreateTable(ctx, conn)
			if err != nil {
				return f.fail(&MigrationError{
					Op:     "migrate",
					Schema: schema,
					Reason: fmt.Sprintf("could not create history table %s", mgr.QuotedTable()),
					Err:    err,
				})
			}
		}
	}

	// Read existing migration history
	records, err := mgr.GetRecords(ctx, conn)
	if err != nil {
		return f.fail(&MigrationError{
			Op:     "migrate",
			Schema: schema,
			Reason: fmt.Sprintf("could not read history table %s. No migration ran", mgr.QuotedTable()),
			Err:    err,
		})
	}

	if err := f.failedHistoryError(schema, records); err != nil {
		return err
	}

	// Discover local/embed files
	discovered, err := f.discoverMigrations()
	if err != nil {
		return f.fail(&MigrationError{
			Op:     "migrate",
			Schema: schema,
			Reason: fmt.Sprintf("could not load migration files from %s. No migration ran", strings.Join(f.cfg.Locations, ", ")),
			Err:    err,
		})
	}
	f.logDiscovered(schema, discovered)

	// Validate files against history
	err = f.validateInternal(schema, discovered, records)
	if err != nil {
		return err
	}

	// Trigger before migrate callbacks
	if err := f.trigger(ctx, conn, EventBeforeMigrate, CallbackInfo{Event: EventBeforeMigrate}, schema); err != nil {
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
			return f.fail(&MigrationError{
				Op:     "migrate",
				Schema: schema,
				Reason: fmt.Sprintf("target version %q is not a valid version. No migration ran", f.cfg.Target),
				Err:    err,
			})
		}
		targetVer = &t
	}

	// Split discovered into target lists
	sqlParser := parser.NewSQLParser(f.cfg.Placeholders, f.cfg.PlaceholderPrefix, f.cfg.PlaceholderSuffix)

	if err := f.duplicateVersionError(schema, discovered); err != nil {
		return err
	}

	// Track version execution order
	var latestAppliedVersion *migration.Version
	for _, r := range records {
		if r.Version != nil && (r.Type == string(migration.TypeVersioned) || r.Type == string(migration.TypeBaseline)) {
			v, err := migration.ParseVersion(*r.Version)
			if err != nil {
				return f.fail(&MigrationError{
					Op:      "migrate",
					Schema:  schema,
					Version: *r.Version,
					Script:  r.Script,
					Reason:  fmt.Sprintf("history row installed_rank %d has a version that cannot be ordered, so out-of-order checks cannot be trusted. No migration ran", r.InstalledRank),
					Err:     err,
				})
			}
			if latestAppliedVersion == nil || v.Compare(*latestAppliedVersion) > 0 {
				copied := v
				latestAppliedVersion = &copied
			}
		}
	}

	var alreadyNames, aboveNames, undoNames, repeatableSame []string
	appliedN := 0

	for _, mig := range discovered {
		ver := ""
		if mig.Version != nil {
			ver = mig.Version.String()
		}

		if mig.Type == migration.TypeUndo {
			undoNames = append(undoNames, mig.Script)
			continue
		}

		if mig.Type == migration.TypeVersioned {
			if targetVer != nil && mig.Version.Compare(*targetVer) > 0 {
				aboveNames = append(aboveNames, fmt.Sprintf("%s (version %s is above target %s)", mig.Script, ver, f.cfg.Target))
				continue
			}

			hist, exists := appliedVersions[ver]
			if exists {
				if !hist.Success {
					return f.failedHistoryError(schema, []history.HistoryRecord{hist})
				}
				label := mig.Script
				if hist.Type == string(migration.TypeBaseline) {
					label = fmt.Sprintf("%s (version %s is already covered by the baseline row)", mig.Script, ver)
				}
				alreadyNames = append(alreadyNames, label)
				continue
			}

			if latestAppliedVersion != nil && mig.Version.Compare(*latestAppliedVersion) < 0 {
				if !f.cfg.OutOfOrder {
					return f.fail(&MigrationError{
						Op:      "migrate",
						Schema:  schema,
						Version: ver,
						Script:  mig.Script,
						Reason: fmt.Sprintf("refusing to skip this migration: version %s is older than the latest applied version %s and OutOfOrder is false. Set WithOutOfOrder(true) to apply it, or remove the file if it must not run. Leaving it unapplied would succeed with the schema missing this version",
							ver, latestAppliedVersion.String()),
					})
				}
				if f.log != nil {
					f.log.Info("applying out-of-order migration", "script", mig.Script, "version", ver, "latest_applied", latestAppliedVersion.String(), "schema", schema)
				}
			}

			maxRank++
			if err = f.executeMigration(ctx, conn, mgr, sqlParser, mig, maxRank, schema); err != nil {
				return err
			}
			appliedN++
			continue
		}

		if mig.Type == migration.TypeRepeatable {
			hist, exists := appliedRepeatables[mig.Script]
			if exists && hist.Success && hist.Checksum == mig.Checksum {
				repeatableSame = append(repeatableSame, mig.Script)
				continue
			}
			reason := "it has not been applied"
			if exists && !hist.Success {
				reason = "the previous attempt failed"
			} else if exists && hist.Checksum != mig.Checksum {
				reason = fmt.Sprintf("its checksum changed from %s to %s", hist.Checksum, mig.Checksum)
			}
			if f.log != nil {
				f.log.Info("applying repeatable migration", "script", mig.Script, "schema", schema, "reason", reason)
			}
			maxRank++
			if err = f.executeMigration(ctx, conn, mgr, sqlParser, mig, maxRank, schema); err != nil {
				return err
			}
			appliedN++
		}
	}

	f.logSkipSummary(schema, appliedN, alreadyNames, aboveNames, undoNames, repeatableSame)

	// Trigger after migrate callbacks
	if err := f.trigger(ctx, conn, EventAfterMigrate, CallbackInfo{Event: EventAfterMigrate}, schema); err != nil {
		return err
	}

	return nil
}

func (f *Flyway) duplicateVersionError(schema string, discovered []migration.Migration) error {
	seen := make(map[string]string)
	for _, mig := range discovered {
		if mig.Type != migration.TypeVersioned || mig.Version == nil {
			continue
		}
		ver := mig.Version.String()
		if prev, ok := seen[ver]; ok {
			return f.fail(&MigrationError{
				Op:      "migrate",
				Schema:  schema,
				Version: ver,
				Script:  mig.Script,
				Reason:  fmt.Sprintf("version %s is declared by both %q and %q. Neither file was applied. Remove or rename one of them", ver, prev, mig.Script),
			})
		}
		seen[ver] = mig.Script
	}
	return nil
}

func (f *Flyway) failedHistoryError(schema string, records []history.HistoryRecord) error {
	var failed []string
	var first *history.HistoryRecord
	for i := range records {
		rec := &records[i]
		if rec.Success {
			continue
		}
		if first == nil {
			first = rec
		}
		ver := displayVersion(rec.Version)
		if ver == "" {
			ver = "(none)"
		}
		failed = append(failed, fmt.Sprintf("version %s script %q description %q installed_rank %d", ver, rec.Script, rec.Description, rec.InstalledRank))
	}
	if len(failed) == 0 {
		return nil
	}
	me := &MigrationError{
		Op:     "migrate",
		Schema: schema,
		Reason: "schema history has a failed migration, so nothing else was applied. The original database error is not stored on that row. Fix the script and call Repair before migrating again: " + strings.Join(failed, "; "),
	}
	if first != nil {
		me.Version = displayVersion(first.Version)
		me.Script = first.Script
	}
	return f.fail(me)
}

func (f *Flyway) logDiscovered(schema string, discovered []migration.Migration) {
	if f.log == nil {
		return
	}
	if len(discovered) == 0 {
		f.log.Warn("no migration scripts found; nothing will be applied",
			"locations", strings.Join(f.cfg.Locations, ", "),
			"schema", schema,
			"reason", "the location exists but has no valid V*__*.sql, R__*.sql, or U*__*.sql files",
		)
		return
	}
	names := make([]string, len(discovered))
	for i, mig := range discovered {
		names[i] = mig.Script
	}
	f.log.Info("discovered migration scripts",
		"count", len(discovered),
		"scripts", strings.Join(names, ", "),
		"locations", strings.Join(f.cfg.Locations, ", "),
		"schema", schema,
	)
}

func (f *Flyway) logSkipSummary(schema string, applied int, already, above, undo, repeatableSame []string) {
	if f.log == nil {
		return
	}
	f.log.Info("migrate finished", "schema", schema, "applied", applied)
	if len(already) > 0 {
		f.log.Info("migrations not applied because they are already in history", "schema", schema, "count", len(already), "scripts", strings.Join(already, ", "))
	}
	if len(above) > 0 {
		f.log.Info("migrations not applied because they are above the target", "schema", schema, "count", len(above), "scripts", strings.Join(above, ", "))
	}
	if len(undo) > 0 {
		f.log.Info("undo scripts were not applied", "schema", schema, "count", len(undo), "scripts", strings.Join(undo, ", "), "reason", "Migrate does not run undo scripts")
	}
	if len(repeatableSame) > 0 {
		f.log.Info("repeatable migrations not re-applied because the checksum is unchanged", "schema", schema, "count", len(repeatableSame), "scripts", strings.Join(repeatableSame, ", "))
	}
}

// executeMigration handles parsing statements, transactional wrapping, execution, and history updates.
func (f *Flyway) executeMigration(ctx context.Context, conn *sql.Conn, mgr *history.Manager, sqlParser *parser.SQLParser, mig migration.Migration, rank int, schema string) error {
	ver := ""
	var verStr *string
	if mig.Version != nil {
		ver = mig.Version.String()
		verStr = &ver
	}

	active := sqlParser
	if !f.cfg.PlaceholderReplacement {
		active = parser.NewSQLParser(nil, f.cfg.PlaceholderPrefix, f.cfg.PlaceholderSuffix)
	} else {
		replaced := sqlParser.ReplacePlaceholders(mig.Content)
		missing := sqlParser.UnresolvedPlaceholders(replaced)
		if len(missing) > 0 {
			return f.fail(&MigrationError{
				Op:      "migrate",
				Schema:  schema,
				Version: ver,
				Script:  mig.Script,
				Reason:  fmt.Sprintf("unresolved placeholder(s) %s. The script was not executed. Pass every token with WithPlaceholders, or set PlaceholderReplacement to false to keep the text as written", strings.Join(missing, ", ")),
			})
		}
	}

	statements, err := active.SplitStatements(mig.Content, f.dialect.Name())
	if err != nil {
		return f.fail(&MigrationError{
			Op:      "migrate",
			Schema:  schema,
			Version: ver,
			Script:  mig.Script,
			Reason:  "could not split the script into statements. Nothing was executed and no history row was written",
			Err:     err,
		})
	}
	if len(statements) == 0 && f.log != nil {
		f.log.Warn("migration has no executable statements; recording it as successful", "script", mig.Script, "version", ver, "schema", schema)
	}

	cbInfo := CallbackInfo{
		Event:       EventBeforeEach,
		Version:     ver,
		Script:      mig.Script,
		Description: mig.Description,
	}
	if err := f.trigger(ctx, conn, EventBeforeEach, cbInfo, schema); err != nil {
		return err
	}

	startTime := time.Now()
	useTx := !isTransactionDisabled(mig.Content)
	if f.log != nil {
		f.log.Info("applying migration",
			"script", mig.Script,
			"version", ver,
			"type", string(mig.Type),
			"schema", schema,
			"statements", len(statements),
			"transaction", useTx,
			"installed_rank", rank,
		)
	}

	var execErr error
	var failedSQL string
	failedIdx := 0
	phase := "statement"

	if useTx {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return f.fail(&MigrationError{
				Op:      "migrate",
				Schema:  schema,
				Version: ver,
				Script:  mig.Script,
				Reason:  "could not start a transaction. No statements were executed and no history row was written",
				Err:     err,
			})
		}

		for i, stmt := range statements {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				execErr = err
				failedSQL = stmt
				failedIdx = i + 1
				_ = tx.Rollback()
				break
			}
		}

		if execErr == nil {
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
			if execErr != nil {
				phase = "history"
				_ = tx.Rollback()
			} else if err := tx.Commit(); err != nil {
				phase = "commit"
				execErr = err
			}
		}
	} else {
		for i, stmt := range statements {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				execErr = err
				failedSQL = stmt
				failedIdx = i + 1
				break
			}
		}
	}

	executionDuration := int(time.Since(startTime).Milliseconds())

	if execErr != nil {
		recorded := true
		histErr := mgr.InsertRecord(ctx, conn, history.HistoryRecord{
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
		if histErr != nil {
			recorded = false
			execErr = errors.Join(execErr, fmt.Errorf("could not record the failure in %s: %w", mgr.QuotedTable(), histErr))
		}
		return f.fail(&MigrationError{
			Op:             "migrate",
			Schema:         schema,
			Version:        ver,
			Script:         mig.Script,
			Reason:         executionFailureReason(useTx, phase, failedIdx, recorded, mgr.QuotedTable(), rank),
			SQL:            truncateSQL(failedSQL),
			StatementIndex: failedIdx,
			StatementCount: len(statements),
			Err:            execErr,
		})
	}

	// If transaction was disabled, we write success now. Transactional success was committed with the statements.
	if !useTx {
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
			return f.fail(&MigrationError{
				Op:      "migrate",
				Schema:  schema,
				Version: ver,
				Script:  mig.Script,
				Reason:  fmt.Sprintf("the script ran outside a transaction, so its statements are already committed, but the success row could not be written to %s. The next Migrate will try to run it again", mgr.QuotedTable()),
				Err:     err,
			})
		}
	}

	if f.log != nil {
		f.log.Info("applied migration", "script", mig.Script, "version", ver, "schema", schema, "execution_ms", executionDuration, "installed_rank", rank)
	}

	cbInfo.Event = EventAfterEach
	cbInfo.ExecutionTime = executionDuration
	if err := f.trigger(ctx, conn, EventAfterEach, cbInfo, schema); err != nil {
		return err
	}

	return nil
}

func executionFailureReason(useTx bool, phase string, idx int, recorded bool, table string, rank int) string {
	var outcome string
	switch {
	case phase == "history" && useTx:
		outcome = fmt.Sprintf("The statements were rolled back because the success row could not be written to %s, so this script changed nothing", table)
	case phase == "commit":
		outcome = "The statements ran but the transaction commit failed. Whether they were saved depends on the database; check it before retrying"
	case useTx:
		outcome = "The transaction was rolled back, so this script changed nothing"
	case idx <= 1:
		outcome = "This script does not run in a transaction, and this statement was not committed"
	default:
		outcome = "This script does not run in a transaction. Statements before this one are already committed"
	}

	record := fmt.Sprintf("The failure was recorded in %s (installed_rank %d, success=false). Fix the script and call Repair before the next Migrate", table, rank)
	if !recorded {
		record = fmt.Sprintf("The failure row could not be written to %s. Repair cannot clear this attempt until that insert works. The insert error is included below", table)
	}
	return outcome + ". " + record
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
		return f.fail(&MigrationError{
			Op:     "validate",
			Schema: schema,
			Reason: "could not read the schema history table",
			Err:    err,
		})
	}
	if !exists {
		return f.fail(&MigrationError{
			Op:     "validate",
			Schema: schema,
			Reason: fmt.Sprintf("history table %s does not exist, so there is nothing to validate. Migrate creates it. If the schema is wrong, check WithSchema and the connection search_path", mgr.QuotedTable()),
		})
	}

	records, err := mgr.GetRecords(ctx, conn)
	if err != nil {
		return f.fail(&MigrationError{
			Op:     "validate",
			Schema: schema,
			Reason: fmt.Sprintf("could not read history table %s", mgr.QuotedTable()),
			Err:    err,
		})
	}

	discovered, err := f.discoverMigrations()
	if err != nil {
		return f.fail(&MigrationError{
			Op:     "validate",
			Schema: schema,
			Reason: fmt.Sprintf("could not load migration files from %s", strings.Join(f.cfg.Locations, ", ")),
			Err:    err,
		})
	}

	if err := f.validateInternal(schema, discovered, records); err != nil {
		return err
	}
	if f.log != nil {
		f.log.Info("validation succeeded", "schema", schema, "table", f.cfg.Table, "scripts", len(discovered))
	}
	return nil
}

func (f *Flyway) validateInternal(schema string, discovered []migration.Migration, records []history.HistoryRecord) error {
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
					return f.fail(&MigrationError{
						Op:      "validate",
						Schema:  schema,
						Version: *rec.Version,
						Script:  rec.Script,
						Reason:  fmt.Sprintf("script %q for version %s is in history but not in %s. Restore the file, or set WithIgnoreMissing(true) if that absence is intentional", rec.Script, *rec.Version, strings.Join(f.cfg.Locations, ", ")),
					})
				}
				if f.log != nil {
					f.log.Warn("ignoring a history row whose script is missing locally because IgnoreMissing is true",
						"schema", schema,
						"version", *rec.Version,
						"script", rec.Script,
						"locations", strings.Join(f.cfg.Locations, ", "),
					)
				}
				continue
			}

			if rec.Success && disc.Checksum != rec.Checksum {
				return f.fail(&MigrationError{
					Op:      "validate",
					Schema:  schema,
					Version: *rec.Version,
					Script:  rec.Script,
					Reason: fmt.Sprintf("checksum mismatch. The applied script was edited after it ran. History checksum is %s, local file checksum is %s. Restore the original file, or call Repair to accept the new checksum",
						rec.Checksum, disc.Checksum),
				})
			}
		} else {
			// Repeatable
			disc, found := discMap[rec.Script]
			if !found {
				if !f.cfg.IgnoreMissing {
					return f.fail(&MigrationError{
						Op:     "validate",
						Schema: schema,
						Script: rec.Script,
						Reason: fmt.Sprintf("repeatable script %q is in history but not in %s. Restore the file, or set WithIgnoreMissing(true) if that absence is intentional", rec.Script, strings.Join(f.cfg.Locations, ", ")),
					})
				}
				if f.log != nil {
					f.log.Warn("ignoring a repeatable history row whose script is missing locally because IgnoreMissing is true",
						"schema", schema,
						"script", rec.Script,
					)
				}
				continue
			}
			if rec.Success && disc.Checksum != rec.Checksum && f.log != nil {
				f.log.Warn("repeatable checksum differs from history; validation allows it and Migrate will re-apply the script",
					"schema", schema,
					"script", rec.Script,
					"history_checksum", rec.Checksum,
					"file_checksum", disc.Checksum,
				)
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
		return f.fail(&MigrationError{
			Op:     "repair",
			Schema: schema,
			Reason: "could not read the schema history table. Repair did not change anything",
			Err:    err,
		})
	}
	if !exists {
		return f.fail(&MigrationError{
			Op:     "repair",
			Schema: schema,
			Reason: fmt.Sprintf("history table %s does not exist, so there is nothing to repair. This usually means Migrate has not created it yet (the schema is missing, the migration location is wrong, or Migrate failed first). Repair does not explain a script failure; check the Migrate error. If the schema is wrong, check WithSchema and the connection search_path", mgr.QuotedTable()),
		})
	}

	records, err := mgr.GetRecords(ctx, conn)
	if err != nil {
		return f.fail(&MigrationError{
			Op:     "repair",
			Schema: schema,
			Reason: fmt.Sprintf("could not read history table %s. Repair did not change anything", mgr.QuotedTable()),
			Err:    err,
		})
	}

	discovered, err := f.discoverMigrations()
	if err != nil {
		return f.fail(&MigrationError{
			Op:     "repair",
			Schema: schema,
			Reason: fmt.Sprintf("could not load migration files from %s. Repair did not change anything", strings.Join(f.cfg.Locations, ", ")),
			Err:    err,
		})
	}

	discVerMap := make(map[string]migration.Migration)
	discScriptMap := make(map[string]migration.Migration)
	for _, m := range discovered {
		discScriptMap[m.Script] = m
		if m.Version != nil {
			discVerMap[m.Version.String()] = m
		}
	}

	deleted := 0
	realigned := 0
	for _, rec := range records {
		ver := displayVersion(rec.Version)
		if !rec.Success {
			// 1. Delete failed migrations so they retry
			err = mgr.DeleteRecord(ctx, conn, rec.InstalledRank)
			if err != nil {
				return f.fail(&MigrationError{
					Op:      "repair",
					Schema:  schema,
					Version: ver,
					Script:  rec.Script,
					Reason:  fmt.Sprintf("could not delete failed history row installed_rank %d from %s. The failed row is still there, so Migrate will keep refusing to run", rec.InstalledRank, mgr.QuotedTable()),
					Err:     err,
				})
			}
			deleted++
			if f.log != nil {
				f.log.Info("repair removed failed history row",
					"schema", schema,
					"script", rec.Script,
					"version", ver,
					"installed_rank", rec.InstalledRank,
					"reason", "failed rows are deleted so Migrate can run the script again. Repair does not include the original database error",
				)
			}
			continue
		}

		// 2. Fix checksum mismatches
		if rec.Version != nil {
			disc, found := discVerMap[*rec.Version]
			if !found {
				if f.log != nil {
					f.log.Warn("repair left a history row unchanged because the local script is missing",
						"schema", schema, "script", rec.Script, "version", ver, "installed_rank", rec.InstalledRank)
				}
				continue
			}
			if disc.Checksum != rec.Checksum {
				err = mgr.UpdateRecord(ctx, conn, rec.InstalledRank, disc.Checksum, true)
				if err != nil {
					return f.fail(&MigrationError{
						Op:      "repair",
						Schema:  schema,
						Version: ver,
						Script:  rec.Script,
						Reason:  fmt.Sprintf("could not update the checksum for installed_rank %d in %s from %s to %s", rec.InstalledRank, mgr.QuotedTable(), rec.Checksum, disc.Checksum),
						Err:     err,
					})
				}
				realigned++
				if f.log != nil {
					f.log.Info("repair updated checksum", "schema", schema, "script", rec.Script, "version", ver, "installed_rank", rec.InstalledRank, "from", rec.Checksum, "to", disc.Checksum)
				}
			}
		} else {
			disc, found := discScriptMap[rec.Script]
			if !found {
				if f.log != nil {
					f.log.Warn("repair left a repeatable history row unchanged because the local script is missing",
						"schema", schema, "script", rec.Script, "installed_rank", rec.InstalledRank)
				}
				continue
			}
			if disc.Checksum != rec.Checksum {
				err = mgr.UpdateRecord(ctx, conn, rec.InstalledRank, disc.Checksum, true)
				if err != nil {
					return f.fail(&MigrationError{
						Op:     "repair",
						Schema: schema,
						Script: rec.Script,
						Reason: fmt.Sprintf("could not update the checksum for repeatable installed_rank %d in %s from %s to %s", rec.InstalledRank, mgr.QuotedTable(), rec.Checksum, disc.Checksum),
						Err:    err,
					})
				}
				realigned++
				if f.log != nil {
					f.log.Info("repair updated checksum", "schema", schema, "script", rec.Script, "installed_rank", rec.InstalledRank, "from", rec.Checksum, "to", disc.Checksum)
				}
			}
		}
	}

	if f.log != nil {
		f.log.Info("repair finished", "schema", schema, "failed_rows_removed", deleted, "checksums_updated", realigned)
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
		return f.fail(&MigrationError{
			Op:     "baseline",
			Schema: schema,
			Reason: "could not read the schema history table. No baseline row was written",
			Err:    err,
		})
	}

	if !exists {
		err = mgr.CreateTable(ctx, conn)
		if err != nil {
			return f.fail(&MigrationError{
				Op:      "baseline",
				Schema:  schema,
				Version: f.cfg.BaselineVersion,
				Reason:  fmt.Sprintf("could not create history table %s", mgr.QuotedTable()),
				Err:     err,
			})
		}
	} else {
		records, err := mgr.GetRecords(ctx, conn)
		if err != nil {
			return f.fail(&MigrationError{
				Op:     "baseline",
				Schema: schema,
				Reason: fmt.Sprintf("could not read history table %s", mgr.QuotedTable()),
				Err:    err,
			})
		}
		if len(records) > 0 {
			return f.fail(&MigrationError{
				Op:      "baseline",
				Schema:  schema,
				Version: f.cfg.BaselineVersion,
				Reason:  fmt.Sprintf("history table %s already has %d row(s). Baseline only runs on an empty history", mgr.QuotedTable(), len(records)),
			})
		}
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
		return f.fail(&MigrationError{
			Op:      "baseline",
			Schema:  schema,
			Version: f.cfg.BaselineVersion,
			Reason:  fmt.Sprintf("could not insert the baseline row into %s", mgr.QuotedTable()),
			Err:     err,
		})
	}
	if f.log != nil {
		f.log.Info("baseline recorded", "schema", schema, "version", f.cfg.BaselineVersion, "table", mgr.QuotedTable())
	}
	return nil
}

// Clean drops all database schema objects (disabled by default).
func (f *Flyway) Clean(ctx context.Context) error {
	if f.cfg.CleanDisabled {
		return f.fail(&MigrationError{
			Op:     "clean",
			Schema: f.cfg.Schema,
			Reason: "clean is disabled. Set WithCleanDisabled(false) to drop the schema. No objects were dropped",
		})
	}

	conn, schema, err := f.getPinnedConn(ctx)
	if err != nil {
		return err
	}
	defer f.releasePinnedConn(ctx, conn, schema)

	// Trigger callbacks
	if err := f.trigger(ctx, conn, EventBeforeClean, CallbackInfo{Event: EventBeforeClean}, schema); err != nil {
		return err
	}

	err = f.dialect.CleanSchema(ctx, conn, schema)
	if err != nil {
		return f.fail(&MigrationError{
			Op:     "clean",
			Schema: schema,
			Reason: "could not drop schema objects. The schema may be partially dropped",
			Err:    err,
		})
	}

	if err := f.trigger(ctx, conn, EventAfterClean, CallbackInfo{Event: EventAfterClean}, schema); err != nil {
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
		return nil, f.fail(&MigrationError{
			Op:     "info",
			Schema: schema,
			Reason: "could not read the schema history table",
			Err:    err,
		})
	}

	var records []history.HistoryRecord
	if exists {
		records, err = mgr.GetRecords(ctx, conn)
		if err != nil {
			return nil, f.fail(&MigrationError{
				Op:     "info",
				Schema: schema,
				Reason: fmt.Sprintf("could not read history table %s", mgr.QuotedTable()),
				Err:    err,
			})
		}
	}

	discovered, err := f.discoverMigrations()
	if err != nil {
		return nil, f.fail(&MigrationError{
			Op:     "info",
			Schema: schema,
			Reason: fmt.Sprintf("could not load migration files from %s", strings.Join(f.cfg.Locations, ", ")),
			Err:    err,
		})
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
