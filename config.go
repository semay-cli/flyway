package flyway

import (
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config holds the full parameter set for running Flyway.
type Config struct {
	Driver string      `json:"driver" yaml:"driver"`
	DSN    string      `json:"dsn" yaml:"dsn"`
	DB     *sql.DB     `json:"-" yaml:"-"` // Pre-configured DB client handle, if provided
	FS     interface{} `json:"-" yaml:"-"` // Must be fs.FS if loading embedded migrations

	Locations []string `json:"locations" yaml:"locations"`
	Table     string   `json:"table" yaml:"table"`
	Schema    string   `json:"schema" yaml:"schema"`

	Target              string `json:"target" yaml:"target"`
	BaselineVersion     string `json:"baselineVersion" yaml:"baselineVersion"`
	BaselineDescription string `json:"baselineDescription" yaml:"baselineDescription"`
	BaselineOnMigrate   bool   `json:"baselineOnMigrate" yaml:"baselineOnMigrate"`
	OutOfOrder          bool   `json:"outOfOrder" yaml:"outOfOrder"`
	IgnoreMissing       bool   `json:"ignoreMissing" yaml:"ignoreMissing"`
	IgnoreFuture        bool   `json:"ignoreFuture" yaml:"ignoreFuture"`
	CleanDisabled       bool   `json:"cleanDisabled" yaml:"cleanDisabled"`

	Placeholders           map[string]string `json:"placeholders" yaml:"placeholders"`
	PlaceholderPrefix      string            `json:"placeholderPrefix" yaml:"placeholderPrefix"`
	PlaceholderSuffix      string            `json:"placeholderSuffix" yaml:"placeholderSuffix"`
	PlaceholderReplacement bool              `json:"placeholderReplacement" yaml:"placeholderReplacement"`

	LockRetryCount    int           `json:"lockRetryCount" yaml:"lockRetryCount"`
	LockRetryInterval time.Duration `json:"lockRetryInterval" yaml:"lockRetryInterval"`
	Timeout           time.Duration `json:"timeout" yaml:"timeout"`

	Callbacks Callbacks `json:"-" yaml:"-"`
	// Logger receives why each script ran, was skipped, or failed.
	// Nil uses the stderr logger. *slog.Logger implements Logger.
	Logger Logger `json:"-" yaml:"-"`
}

// DefaultConfig outputs standard, production-safe configuration defaults.
func DefaultConfig() Config {
	return Config{
		Table:                  "flyway_schema_history",
		Locations:              []string{"filesystem:db/migration"},
		BaselineVersion:        "1",
		BaselineDescription:    "Baseline",
		CleanDisabled:          true, // High safety default
		PlaceholderPrefix:      "${",
		PlaceholderSuffix:      "}",
		PlaceholderReplacement: true,
		LockRetryCount:         5,
		LockRetryInterval:      2 * time.Second,
	}
}

// LoadFromEnv overrides configuration values using process environment variables.
func (c *Config) LoadFromEnv() {
	if v := os.Getenv("FLYWAY_DRIVER"); v != "" {
		c.Driver = v
	}
	if v := os.Getenv("FLYWAY_DSN"); v != "" {
		c.DSN = v
	}
	if v := os.Getenv("FLYWAY_LOCATIONS"); v != "" {
		c.Locations = strings.Split(v, ",")
	}
	if v := os.Getenv("FLYWAY_TABLE"); v != "" {
		c.Table = v
	}
	if v := os.Getenv("FLYWAY_SCHEMA"); v != "" {
		c.Schema = v
	}
	if v := os.Getenv("FLYWAY_TARGET"); v != "" {
		c.Target = v
	}
	if v := os.Getenv("FLYWAY_BASELINE_VERSION"); v != "" {
		c.BaselineVersion = v
	}
	if v := os.Getenv("FLYWAY_BASELINE_DESCRIPTION"); v != "" {
		c.BaselineDescription = v
	}
	if v := os.Getenv("FLYWAY_BASELINE_ON_MIGRATE"); v != "" {
		c.BaselineOnMigrate = v == "true"
	}
	if v := os.Getenv("FLYWAY_OUT_OF_ORDER"); v != "" {
		c.OutOfOrder = v == "true"
	}
	if v := os.Getenv("FLYWAY_IGNORE_MISSING"); v != "" {
		c.IgnoreMissing = v == "true"
	}
	if v := os.Getenv("FLYWAY_IGNORE_FUTURE"); v != "" {
		c.IgnoreFuture = v == "true"
	}
	if v := os.Getenv("FLYWAY_CLEAN_DISABLED"); v != "" {
		c.CleanDisabled = v != "false"
	}

	// Read placeholders prefixed with FLYWAY_PLACEHOLDER_
	for _, env := range os.Environ() {
		if strings.HasPrefix(env, "FLYWAY_PLACEHOLDER_") {
			parts := strings.SplitN(env, "=", 2)
			if len(parts) == 2 {
				key := strings.TrimPrefix(parts[0], "FLYWAY_PLACEHOLDER_")
				if c.Placeholders == nil {
					c.Placeholders = make(map[string]string)
				}
				c.Placeholders[strings.ToLower(key)] = parts[1]
			}
		}
	}
}

// LoadJSONConfig parses a configuration file from JSON.
func LoadJSONConfig(r io.Reader) (Config, error) {
	cfg := DefaultConfig()
	if err := json.NewDecoder(r).Decode(&cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// LoadYAMLConfig parses a configuration file from YAML.
func LoadYAMLConfig(r io.Reader) (Config, error) {
	cfg := DefaultConfig()
	if err := yaml.NewDecoder(r).Decode(&cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// Option modifies a Config during functional instantiation.
type Option func(*Config)

func WithDriver(d string) Option {
	return func(c *Config) { c.Driver = d }
}

func WithDSN(d string) Option {
	return func(c *Config) { c.DSN = d }
}

func WithDB(db *sql.DB) Option {
	return func(c *Config) { c.DB = db }
}

func WithLocations(locs ...string) Option {
	return func(c *Config) { c.Locations = locs }
}

func WithTable(table string) Option {
	return func(c *Config) { c.Table = table }
}

func WithSchema(schema string) Option {
	return func(c *Config) { c.Schema = schema }
}

func WithTarget(target string) Option {
	return func(c *Config) { c.Target = target }
}

func WithBaselineVersion(v string) Option {
	return func(c *Config) { c.BaselineVersion = v }
}

func WithBaselineDescription(desc string) Option {
	return func(c *Config) { c.BaselineDescription = desc }
}

func WithBaselineOnMigrate(b bool) Option {
	return func(c *Config) { c.BaselineOnMigrate = b }
}

func WithOutOfOrder(b bool) Option {
	return func(c *Config) { c.OutOfOrder = b }
}

func WithIgnoreMissing(b bool) Option {
	return func(c *Config) { c.IgnoreMissing = b }
}

func WithIgnoreFuture(b bool) Option {
	return func(c *Config) { c.IgnoreFuture = b }
}

func WithCleanDisabled(b bool) Option {
	return func(c *Config) { c.CleanDisabled = b }
}

func WithPlaceholders(p map[string]string) Option {
	return func(c *Config) { c.Placeholders = p }
}

func WithPlaceholderPrefix(prefix string) Option {
	return func(c *Config) { c.PlaceholderPrefix = prefix }
}

func WithPlaceholderSuffix(suffix string) Option {
	return func(c *Config) { c.PlaceholderSuffix = suffix }
}

func WithLogger(l Logger) Option {
	return func(c *Config) { c.Logger = l }
}

func WithCallback(event Event, cb Callback) Option {
	return func(c *Config) {
		switch event {
		case EventBeforeMigrate:
			c.Callbacks.BeforeMigrate = append(c.Callbacks.BeforeMigrate, cb)
		case EventAfterMigrate:
			c.Callbacks.AfterMigrate = append(c.Callbacks.AfterMigrate, cb)
		case EventBeforeEach:
			c.Callbacks.BeforeEach = append(c.Callbacks.BeforeEach, cb)
		case EventAfterEach:
			c.Callbacks.AfterEach = append(c.Callbacks.AfterEach, cb)
		case EventBeforeValidate:
			c.Callbacks.BeforeValidate = append(c.Callbacks.BeforeValidate, cb)
		case EventAfterValidate:
			c.Callbacks.AfterValidate = append(c.Callbacks.AfterValidate, cb)
		case EventBeforeClean:
			c.Callbacks.BeforeClean = append(c.Callbacks.BeforeClean, cb)
		case EventAfterClean:
			c.Callbacks.AfterClean = append(c.Callbacks.AfterClean, cb)
		}
	}
}
