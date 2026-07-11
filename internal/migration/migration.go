package migration

import (
	"fmt"
	"strings"
)

type MigrationType string

const (
	TypeVersioned  MigrationType = "VERSIONED"
	TypeUndo       MigrationType = "UNDO"
	TypeRepeatable MigrationType = "REPEATABLE"
	TypeBaseline   MigrationType = "BASELINE"
)

// Migration represents a discovered migration file or programmatic migration.
type Migration struct {
	Version     *Version      // Nil for repeatable migrations
	Description string
	Type        MigrationType
	Script      string        // The file name or identifier (e.g., "V1__init.sql")
	Checksum    string        // The checksum of the script contents
	Content     string        // The raw SQL contents
}

// ParseMigrationFileName parses a file name according to Flyway conventions.
// It supports configurable prefixes (vPrefix, uPrefix, rPrefix), separator, and suffix.
func ParseMigrationFileName(name, vPrefix, rPrefix, uPrefix, separator, suffix string) (*Version, string, MigrationType, error) {
	if !strings.HasSuffix(name, suffix) {
		return nil, "", "", fmt.Errorf("filename %q does not match configured suffix %q", name, suffix)
	}

	// Remove suffix
	base := name[:len(name)-len(suffix)]

	// Split by separator
	idx := strings.Index(base, separator)
	if idx == -1 {
		return nil, "", "", fmt.Errorf("filename %q does not contain separator %q", name, separator)
	}

	left := base[:idx]
	desc := base[idx+len(separator):]
	desc = strings.ReplaceAll(desc, "_", " ") // standard Flyway behavior replaces underscores in description with spaces

	if desc == "" {
		return nil, "", "", fmt.Errorf("description cannot be empty in filename %q", name)
	}

	// Determine type and parse version if needed
	var mType MigrationType
	var verStr string

	if strings.HasPrefix(left, vPrefix) {
		mType = TypeVersioned
		verStr = left[len(vPrefix):]
	} else if strings.HasPrefix(left, uPrefix) {
		mType = TypeUndo
		verStr = left[len(uPrefix):]
	} else if strings.HasPrefix(left, rPrefix) {
		mType = TypeRepeatable
		verStr = left[len(rPrefix):]
		if verStr != "" {
			return nil, "", "", fmt.Errorf("repeatable migration %q cannot have a version component %q", name, verStr)
		}
	} else {
		return nil, "", "", fmt.Errorf("filename %q does not start with a valid prefix (%q, %q, or %q)", name, vPrefix, uPrefix, rPrefix)
	}

	var version *Version
	if mType == TypeVersioned || mType == TypeUndo {
		v, err := ParseVersion(verStr)
		if err != nil {
			return nil, "", "", fmt.Errorf("failed to parse version from %q: %w", name, err)
		}
		version = &v
	}

	return version, desc, mType, nil
}
