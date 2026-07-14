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

````go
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
		if err := fw.Repair(ctx); err != nil {
			return err
		}

		// Retry
		fw.Migrate(ctx)

	}

	log.Println("Database is up-to-date!")
}
```\n---\n\n## Advanced Go API Usage\n\nBelow is a complete example that also demonstrates how to **repair** a failed migration, run migrations, and print migration status.\n\n```go\npackage main\n\nimport (\n    \"context\"\n    \"database/sql\"\n    \"log\"\n\n    \"github.com/semay-cli/flyway\"\n    _ \"github.com/jackc/pgx/v5/stdlib\"\n)\n\nfunc main() {\n    // 1️⃣ Open DB connection\n    db, err := sql.Open(\"pgx\", \"postgres://user:password@localhost:5432/dbname\")\n    if err != nil {\n        log.Fatalf(\"failed to open DB: %v\", err)\n    }\n    defer db.Close()\n\n    // 2️⃣ Initialise Flyway coordinator\n    fw, err := flyway.New(\n        flyway.DefaultConfig(),\n        flyway.WithDB(db),\n        flyway.WithDriver(\"postgres\"),\n        flyway.WithLocations(\"filesystem:db/migration\"),\n        flyway.WithPlaceholders(map[string]string{\n            \"env\": \"production\",\n        }),\n        // Example callback – logs each script before execution\n        flyway.WithCallback(flyway.EventBeforeEach, func(ctx context.Context, conn *sql.Conn, info flyway.CallbackInfo) error {\n            log.Printf(\"▶ Executing: %s\", info.Script)\n            return nil\n        }),\n    )\n    if err != nil {\n        log.Fatalf(\"flyway init error: %v\", err)\n    }\n    defer fw.Close()\n\n    ctx := context.Background()\n\n    // 3️⃣ Repair any failed rows (idempotent – safe to call repeatedly)\n    if err := fw.Repair(ctx); err != nil {\n        log.Fatalf(\"repair failed: %v\", err)\n    }\n    log.Println(\"✅ Repair completed\")\n\n    // 4️⃣ Run pending migrations\n    if err := fw.Migrate(ctx); err != nil {\n        log.Fatalf(\"migration error: %v\", err)\n    }\n    log.Println(\"✅ All migrations applied\")\n\n    // 5️⃣ Show migration status (equivalent to CLI `info`)\n    info, err := fw.Info(ctx)\n    if err != nil {\n        log.Fatalf(\"info error: %v\", err)\n    }\n    log.Println(\"📊 Migration status\")\n    log.Println(info.Print())\n}\n```\n\n### Configuration options you can tweak\n\n| Option | Description | Example |\n|--------|-------------|---------|\n| `flyway.WithTable(name)` | Custom schema‑history table name (default: `flyway_schema_history`). | `flyway.WithTable(\"my_history\")` |\n| `flyway.WithSchema(name)` | Target schema for migrations (default: empty → driver default). | `flyway.WithSchema(\"public\")` |\n| `flyway.WithTarget(version)` | Stop migration once this version is reached (`\"latest\"` runs everything). | `flyway.WithTarget(\"2\")` |\n| `flyway.WithOutOfOrder(bool)` | Allow applying migrations with a version lower than the current highest. | `flyway.WithOutOfOrder(true)` |\n| `flyway.WithBaselineVersion(v)` | Set the baseline version when `BaselineOnMigrate` is true. | `flyway.WithBaselineVersion(\"1\")` |\n| `flyway.WithBaselineOnMigrate(bool)` | Create the baseline row automatically if the history table is empty. | `flyway.WithBaselineOnMigrate(true)` |\n| `flyway.WithCleanDisabled(bool)` | Disallow `Clean` for safety (default **true**). | `flyway.WithCleanDisabled(false)` |\n| `flyway.WithIgnoreMissing(bool)` | Skip validation errors for missing local scripts. | `flyway.WithIgnoreMissing(true)` |\n| `flyway.WithIgnoreFuture(bool)` | Skip errors for migrations present in the DB but not locally. | `flyway.WithIgnoreFuture(true)` |\n| `flyway.WithPlaceholders(map[string]string)` | Define `${PLACEHOLDER}` values used in scripts. | `flyway.WithPlaceholders(map[string]string{\"env\":\"prod\"})` |\n| `flyway.WithCallback(event, cb)` | Register a callback for any lifecycle event. See the **Custom Callbacks** table above. | `flyway.WithCallback(flyway.EventAfterMigrate, myAfterMigrate)` |\n\nThese options map directly to the environment variables listed in the **Environment Overrides** section (`FLYWAY_TABLE`, `FLYWAY_OUT_OF_ORDER`, etc.).\n\n### Common patterns\n\n* **Idempotent repair** – `fw.Repair(ctx)` can be called at the start of every deployment; if there are no failed rows it becomes a no‑op.\n* **Fail‑fast migration** – The default behaviour aborts on the first failed script. Wrap calls in a retry loop if you need resilience.\n* **Running only a subset** – Use `flyway.WithTarget(\"3\")` to stop after version 3, or `flyway.WithOutOfOrder(true)` if you need to apply a lower version later.\n\n---

---

## CLI Usage

### Build the CLI
Compile the self-contained CLI executable:
```bash
go build -o bin/flyway ./cmd/flyway
````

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

### Detailed Option Behaviors

| Option                               | Enabled (true)                                                                                                                                                               | Disabled (false)                                                                                                               | Effect |
| ------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------ | ------ |
| `flyway.WithOutOfOrder(true)`        | Allows migrations with a lower version than the current highest to be applied (out‑of‑order).                                                                                | Disallows out‑of‑order execution; migration will fail if a lower version appears after a higher one.                           |
| `flyway.WithBaselineOnMigrate(true)` | If the history table is empty, Flyway will insert a baseline row using the configured baseline version/description before applying migrations.                               | No baseline row is inserted automatically; you must ensure the DB is already at the baseline state or run `Baseline` manually. |
| `flyway.WithCleanDisabled(false)`    | Enables the `Clean` operation, allowing the schema history table and all schema objects to be dropped. **Use with caution** – typically only in non‑production environments. | Keeps `Clean` disabled (default) to protect against accidental data loss.                                                      |
| `flyway.WithIgnoreMissing(true)`     | Skips validation errors when a previously‑applied migration script is missing locally. The migration history remains unchanged.                                              | Validation will fail if a migration present in the DB cannot be found locally.                                                 |
| `flyway.WithIgnoreFuture(true)`      | Ignores migrations present in the DB that are not found locally (e.g., newer migrations not yet checked into source).                                                        | Validation will error on “future” migrations that exist in the DB but not locally.                                             |

These flags correspond to the environment variables `FLYWAY_OUT_OF_ORDER`, `FLYWAY_BASELINE_ON_MIGRATE`, `FLYWAY_CLEAN_DISABLED`, `FLYWAY_IGNORE_MISSING`, and `FLYWAY_IGNORE_FUTURE` respectively.

- `FLYWAY_TABLE`
- `FLYWAY_SCHEMA`
- `FLYWAY_TARGET`
- `FLYWAY_OUT_OF_ORDER` (true/false)
- `FLYWAY_CLEAN_DISABLED` (true/false)
- `FLYWAY_PLACEHOLDER_<KEY>` (binds as placeholder variable `${<KEY>}`)

---

## Database Dialect Locks & Schema Clean Behaviors

| Dialect             | Lock Strategy                                                 | Schema Clean Behavior                                               |
| :------------------ | :------------------------------------------------------------ | :------------------------------------------------------------------ |
| **PostgreSQL**      | Session-level advisory locks using FNV-64 hashes.             | Drops views, tables, and sequences recursively with `CASCADE`.      |
| **MySQL / MariaDB** | Session advisory locks using `GET_LOCK(...)`.                 | Disables foreign key checks temporarily, dropping tables and views. |
| **SQLite**          | In-process `sync.Mutex` and transactional `IMMEDIATE` writes. | Drops views, triggers, indexes, and tables from `sqlite_master`.    |
| **SQL Server**      | Session application locks using `sp_getapplock`.              | Drops foreign key constraints, dropping tables, views, and schemas. |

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

_Double underscores (`__`) must separate the version/type prefix from the script description._
