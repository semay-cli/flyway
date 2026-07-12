package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/semay-cli/flyway"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/mattn/go-sqlite3"
	_ "github.com/microsoft/go-mssqldb"
)

const version = "1.0.0"

const usageText = `Flyway Database Migration CLI in Go

Usage:
  flyway [flags] <command>

Commands:
  migrate   Migrates the schema to the latest or target version.
  validate  Validates the applied migrations against local files.
  info      Prints status and version of all migrations.
  repair    Repairs the schema history table checksums and deletes failures.
  baseline  Baselines an existing database at the baseline version.
  clean     Drops all database objects in the schema (requires safety override).
  version   Prints the CLI version.

Flags:
`

func main() {
	fs := flag.NewFlagSet("flyway", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, usageText)
		fs.PrintDefaults()
	}

	configPath := fs.String("config", "", "Path to JSON or YAML configuration file")
	driver := fs.String("driver", "", "Database driver name (postgres, mysql, sqlite3, sqlserver)")
	dsn := fs.String("dsn", "", "Database source name (DSN)")
	locations := fs.String("locations", "", "Comma-separated list of migration locations")
	table := fs.String("table", "", "Schema history table name")
	schema := fs.String("schema", "", "Target database schema")
	target := fs.String("target", "", "Target migration version")
	baselineVer := fs.String("baselineVersion", "", "Baseline version number")
	baselineDesc := fs.String("baselineDescription", "", "Baseline description")
	baselineOnMigrate := fs.Bool("baselineOnMigrate", false, "Baseline when migration runs on an empty DB")
	outOfOrder := fs.Bool("outOfOrder", false, "Allow out-of-order execution of migrations")
	ignoreMissing := fs.Bool("ignoreMissing", false, "Ignore missing migration files during validation")
	ignoreFuture := fs.Bool("ignoreFuture", false, "Ignore future migration files during validation")
	cleanDisabled := fs.Bool("cleanDisabled", true, "Disable clean command for safety")

	if err := fs.Parse(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing flags: %v\n", err)
		os.Exit(1)
	}

	args := fs.Args()
	if len(args) < 1 {
		fs.Usage()
		os.Exit(1)
	}

	cmd := strings.ToLower(args[0])
	if cmd == "version" {
		fmt.Printf("Go Flyway Version %s\n", version)
		os.Exit(0)
	}

	// 1. Load Defaults
	cfg := flyway.DefaultConfig()

	// 2. Load Config File if provided
	if *configPath != "" {
		file, err := os.Open(*configPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error opening config file: %v\n", err)
			os.Exit(1)
		}
		defer file.Close()

		var fileCfg flyway.Config
		if strings.HasSuffix(*configPath, ".json") {
			fileCfg, err = flyway.LoadJSONConfig(file)
		} else if strings.HasSuffix(*configPath, ".yaml") || strings.HasSuffix(*configPath, ".yml") {
			fileCfg, err = flyway.LoadYAMLConfig(file)
		} else {
			fmt.Fprintf(os.Stderr, "Unsupported config file format, must be .json, .yaml, or .yml\n")
			os.Exit(1)
		}

		if err == nil {
			cfg = fileCfg
		} else {
			fmt.Fprintf(os.Stderr, "Error loading config file: %v\n", err)
			os.Exit(1)
		}
	}

	// 3. Load from Env variables (overrides config file)
	cfg.LoadFromEnv()

	// 4. Load from Flags (overrides env and config file)
	if *driver != "" {
		cfg.Driver = *driver
	}
	if *dsn != "" {
		cfg.DSN = *dsn
	}
	if *locations != "" {
		cfg.Locations = strings.Split(*locations, ",")
	}
	if *table != "" {
		cfg.Table = *table
	}
	if *schema != "" {
		cfg.Schema = *schema
	}
	if *target != "" {
		cfg.Target = *target
	}
	if *baselineVer != "" {
		cfg.BaselineVersion = *baselineVer
	}
	if *baselineDesc != "" {
		cfg.BaselineDescription = *baselineDesc
	}
	// Check if CLI flags were explicitly passed
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "baselineOnMigrate":
			cfg.BaselineOnMigrate = *baselineOnMigrate
		case "outOfOrder":
			cfg.OutOfOrder = *outOfOrder
		case "ignoreMissing":
			cfg.IgnoreMissing = *ignoreMissing
		case "ignoreFuture":
			cfg.IgnoreFuture = *ignoreFuture
		case "cleanDisabled":
			cfg.CleanDisabled = *cleanDisabled
		}
	})

	if cfg.Driver == "" || cfg.DSN == "" {
		fmt.Fprintf(os.Stderr, "Error: Both driver and DSN are required. Provide them via flags, env variables, or config file.\n")
		os.Exit(1)
	}

	// Initialize flyway engine
	fw, err := flyway.New(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error initializing flyway engine: %v\n", err)
		os.Exit(1)
	}
	defer fw.Close()

	ctx := context.Background()

	switch cmd {
	case "migrate":
		fmt.Printf("Migrating database...\n")
		if err := fw.Migrate(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "Migration failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Database successfully migrated!\n")

	case "validate":
		fmt.Printf("Validating migrations...\n")
		if err := fw.Validate(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "Validation failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Validation successful! Database matches local migration files.\n")

	case "info":
		fmt.Printf("Fetching migration status info...\n")
		info, err := fw.Info(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get migration info: %v\n", err)
			os.Exit(1)
		}
		fmt.Print(info.Print())

	case "repair":
		fmt.Printf("Repairing migration history...\n")
		if err := fw.Repair(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "Repair failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Migration history repaired successfully!\n")

	case "baseline":
		fmt.Printf("Baselining database...\n")
		if err := fw.Baseline(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "Baseline failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Database baselined at version %s successfully!\n", cfg.BaselineVersion)

	case "clean":
		fmt.Printf("Cleaning schema...\n")
		if err := fw.Clean(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "Clean failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Schema cleaned successfully!\n")

	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %q\n", cmd)
		fs.Usage()
		os.Exit(1)
	}
}
