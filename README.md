# Go Database Migration Library (Flyway equivalent)

A production-quality, zero-dependency database migration library for Go, equivalent to Java's Flyway. It supports versioned migrations, repeatable migrations, out-of-order execution, schema locking, validation, repair, and clean commands.

## Features

- **Standard Go Architecture**: Zero dependencies for the core library. Relies solely on Go's standard library `database/sql`.
- **Migration Types**:
  - **Versioned migrations** (e.g. `V1__init.sql`, `V2_1__add_users.sql`): Run exactly once in ordered sequence.
  - **Repeatable migrations** (e.g. `R__views.sql`): Re-run automatically when their checksum changes.
- **Dialect Support**: Built-in support for PostgreSQL, MySQL, MariaDB, SQLite, and SQL Server.
- **Session-Locked Safety**: Session-pinned database connection (`*sql.Conn`) advisory locks ensure that concurrent migration runs (e.g., in clustered cloud deployments) block until safe.
- **SQL Parser**: Robust stateful rune-based statement splitting, handling string escapes, PostgreSQL dollar-quoted literals, MySQL `DELIMITER`, and SQL Server `GO` blocks.
- **Configuration options**: Options API (functional builders), JSON and YAML config files, and environment variable overrides.
- **Transactional Control**: Non-transactional escape overrides via `-- flyway:no-transaction` comment header (ideal for PostgreSQL concurrently-created indexes).
- **Callbacks**: Lifecycle hooks triggered before/after migrations, validation runs, and schema cleans.
- **CLI**: Executable binary containing all drivers for quick standalone operations.

---

## Installation

```bash
go get github.com/semay-cli/flyway
```

---

## Library Usage (Go API)

Use the functional options API to initialize and run database migrations in your Go application:

```go
package main

import (
	"context"
	"database/sql"
	"log"
	
	"github.com/semay-cli/flyway"
	_ "github.com/jackc/pgx/v5/stdlib" // Import your preferred database driver
)

func main() {
	// 1. Open database connection
	db, err := sql.Open("pgx", "postgres://user:password@localhost:5432/dbname")
	if err != nil {
		log.Fatalf("failed to open database: %v", err)
	}
	defer db.Close()

	// 2. Initialize Flyway coordinator
	fw, err := flyway.New(
		flyway.DefaultConfig(),
		flyway.WithDB(db),
		flyway.WithDriver("postgres"),
		flyway.WithLocations("filesystem:db/migration"),
		flyway.WithPlaceholders(map[string]string{
			"env": "production",
		}),
		flyway.WithCallback(flyway.EventBeforeEach, func(ctx context.Context, conn *sql.Conn, info flyway.CallbackInfo) error {
			log.Printf("Executing script: %s", info.Script)
			return nil
		}),
	)
	if err != nil {
		log.Fatalf("failed to initialize flyway: %v", err)
	}
	defer fw.Close()

	// 3. Execute migrations
	ctx := context.Background()
	if err := fw.Migrate(ctx); err != nil {
		log.Fatalf("migrations failed: %v", err)
	}

	log.Println("Database is up-to-date!")
}
```

---

## CLI Usage

### Build the CLI
Compile the self-contained CLI executable:
```bash
go build -o bin/flyway ./cmd/flyway
```

### Commands
- **`migrate`**: Runs pending migrations.
- **`validate`**: Validates applied migrations against local migration files.
- **`info`**: Outputs the status and execution history of all migrations.
- **`repair`**: Removes failed migration records and repairs checksum mismatches.
- **`baseline`**: Baselines an existing database at a specific version (e.g. `V1`).
- **`clean`**: Drops all objects in the schema (requires `cleanDisabled=false` for safety).

### Example Commands
```bash
# Run migrations using CLI flags
./bin/flyway -driver sqlite3 -dsn test.db -locations db/migration migrate

# Print status info
./bin/flyway -driver sqlite3 -dsn test.db -locations db/migration info
```

---

## Configuration

Settings can be specified using a config file (JSON or YAML), environment variables, or CLI flags.

### Config File Example (`flyway.yaml`)
```yaml
driver: postgres
dsn: "postgres://postgres:secret@localhost:5432/mydb?sslmode=disable"
locations:
  - "filesystem:db/migration"
table: schema_history
schema: public
target: "latest"
outOfOrder: false
ignoreMissing: true
cleanDisabled: true
placeholders:
  my_table_suffix: "_prod"
```

To run with the config file:
```bash
./bin/flyway -config flyway.yaml migrate
```

### Environment Overrides
Environment variables override config file parameters:
- `FLYWAY_DRIVER`
- `FLYWAY_DSN`
- `FLYWAY_LOCATIONS` (comma-separated)
- `FLYWAY_TABLE`
- `FLYWAY_SCHEMA`
- `FLYWAY_TARGET`
- `FLYWAY_OUT_OF_ORDER` (true/false)
- `FLYWAY_CLEAN_DISABLED` (true/false)
- `FLYWAY_PLACEHOLDER_<KEY>` (binds as placeholder variable `${<KEY>}`)

---

## Database Dialect Locks & Schema Clean Behaviors

| Dialect | Lock Strategy | Schema Clean Behavior |
| :--- | :--- | :--- |
| **PostgreSQL** | Session-level advisory locks using FNV-64 hashes. | Drops views, tables, and sequences recursively with `CASCADE`. |
| **MySQL / MariaDB** | Session advisory locks using `GET_LOCK(...)`. | Disables foreign key checks temporarily, dropping tables and views. |
| **SQLite** | In-process `sync.Mutex` and transactional `IMMEDIATE` writes. | Drops views, triggers, indexes, and tables from `sqlite_master`. |
| **SQL Server** | Session application locks using `sp_getapplock`. | Drops foreign key constraints, dropping tables, views, and schemas. |

---

## Custom Callbacks Lifecycle

Register callbacks to hook into major migration events:

1. **`beforeMigrate`**: Triggered before any migration script runs.
2. **`afterMigrate`**: Triggered after all migrations run successfully.
3. **`beforeEach`**: Triggered before a single migration script executes.
4. **`afterEach`**: Triggered after a single migration script executes successfully (includes execution time details).
5. **`beforeValidate`**: Triggered before migrations are validated.
6. **`afterValidate`**: Triggered after successful validation.
7. **`beforeClean`**: Triggered before schema drops.
8. **`afterClean`**: Triggered after schema drops.

---

## Naming Conventions
Migration scripts must follow standard naming rules:
- **Versioned**: `V<Version>__<Description>.sql` (e.g. `V1_2__add_users.sql`).
- **Repeatable**: `R__<Description>.sql` (e.g. `R__views.sql`).
- **Undo** (optional/metadata): `U<Version>__<Description>.sql`.

*Double underscores (`__`) must separate the version/type prefix from the script description.*
