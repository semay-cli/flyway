package migration

import (
	"crypto/sha256"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Provider defines the interface to fetch available migrations.
type Provider interface {
	GetMigrations() ([]Migration, error)
}

// FileProvider discovers SQL migration files from the local filesystem or embedded filesystem.
type FileProvider struct {
	Locations []string
	FS        fs.FS // Used for embed: or classpath: locations
	// Filename pattern settings
	VPrefix   string
	RPrefix   string
	UPrefix   string
	Separator string
	Suffix    string
}

// NewFileProvider creates a new FileProvider with default naming configurations.
func NewFileProvider(locations []string, embeddedFS fs.FS) *FileProvider {
	return &FileProvider{
		Locations: locations,
		FS:        embeddedFS,
		VPrefix:   "V",
		RPrefix:   "R",
		UPrefix:   "U",
		Separator: "__",
		Suffix:    ".sql",
	}
}

// GetMigrations scans the configured locations, parsing and reading migration files.
func (p *FileProvider) GetMigrations() ([]Migration, error) {
	var migrations []Migration
	seen := make(map[string]bool) // Key: Script name, to avoid duplicates across locations or within

	for _, loc := range p.Locations {
		var root fs.FS
		var path string
		var isEmbed bool

		if strings.HasPrefix(loc, "filesystem:") {
			path = loc[len("filesystem:"):]
			root = os.DirFS(path)
			isEmbed = false
		} else if strings.HasPrefix(loc, "embed:") || strings.HasPrefix(loc, "classpath:") {
			if strings.HasPrefix(loc, "embed:") {
				path = loc[len("embed:"):]
			} else {
				path = loc[len("classpath:"):]
			}
			if p.FS == nil {
				return nil, fmt.Errorf("embedded filesystem was not provided but location %q requested it", loc)
			}
			// We will treat the embedded FS as the root, and we will walk starting from path
			root = p.FS
			isEmbed = true
		} else {
			// Default to filesystem
			path = loc
			root = os.DirFS(path)
			isEmbed = false
		}

		err := p.scanFS(root, path, isEmbed, &migrations, seen)
		if err != nil {
			return nil, fmt.Errorf("failed to scan location %q: %w", loc, err)
		}
	}

	// Sort migrations: Versioned first (sorted by Version), then Repeatable (sorted by description or script name)
	sort.Slice(migrations, func(i, j int) bool {
		m1, m2 := migrations[i], migrations[j]
		if m1.Type == TypeVersioned && m2.Type == TypeVersioned {
			return m1.Version.Compare(*m2.Version) < 0
		}
		if m1.Type == TypeVersioned {
			return true // Versioned before Repeatable/Undo
		}
		if m2.Type == TypeVersioned {
			return false
		}
		// Sort repeatables and undos alphabetically by script name
		return m1.Script < m2.Script
	})

	return migrations, nil
}

func (p *FileProvider) scanFS(root fs.FS, startPath string, isEmbed bool, migrations *[]Migration, seen map[string]bool) error {
	// If it's local filesystem and not using os.DirFS directly, we can use filepath.WalkDir
	// But os.DirFS makes walk consistent. The only issue is that os.DirFS does not support absolute paths
	// or paths like "../". So for filesystem, if the path is relative/absolute, we handle it.

	walkFunc := func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}

		name := filepath.Base(path)
		if !strings.HasSuffix(strings.ToLower(name), strings.ToLower(p.Suffix)) {
			return nil
		}

		version, desc, mType, err := ParseMigrationFileName(name, p.VPrefix, p.RPrefix, p.UPrefix, p.Separator, p.Suffix)
		if err != nil {
			return fmt.Errorf("refusing to skip %q: %w. A %s file in a migration location must be named V<version>%s<description>%s, R%s<description>%s, or U<version>%s<description>%s. Rename it or remove it", path, err, p.Suffix, p.Separator, p.Suffix, p.Separator, p.Suffix, p.Separator, p.Suffix)
		}

		if seen[name] {
			return fmt.Errorf("duplicate migration script name discovered: %s", name)
		}

		// Read content
		file, err := root.Open(path)
		if err != nil {
			return fmt.Errorf("failed to open file %s: %w", path, err)
		}
		defer file.Close()

		contentBytes, err := io.ReadAll(file)
		if err != nil {
			return fmt.Errorf("failed to read file %s: %w", path, err)
		}

		content := string(contentBytes)
		checksum := CalculateChecksum(content)

		*migrations = append(*migrations, Migration{
			Version:     version,
			Description: desc,
			Type:        mType,
			Script:      name,
			Checksum:    checksum,
			Content:     content,
		})
		seen[name] = true

		return nil
	}

	// For os.DirFS, startPath is represented by "." because DirFS opens the directory directly.
	// But for embed.FS, startPath is the actual directory in the FS structure.
	var walkRoot string
	var walkFS fs.FS

	if isEmbed {
		walkRoot = startPath
		walkFS = root
	} else {
		// If it's filesystem, we use a helper to support absolute/relative paths cleanly.
		// os.DirFS(".", or absolute) can be tricky if we want walk.
		// Let's create a custom FS or just walk the local directory if it exists.
		walkRoot = "."
		// If the startPath is absolute, os.DirFS(startPath) works perfectly.
		// But fs.WalkDir will walk from ".".
		walkFS = root
	}

	// If walkRoot is empty/doesn't exist, we return an error or skip.
	// We can check if the directory exists first.
	_, err := fs.Stat(walkFS, walkRoot)
	if err != nil {
		if os.IsNotExist(err) {
			// Directory does not exist, return error
			return fmt.Errorf("directory %q does not exist: %w", startPath, err)
		}
		return err
	}

	return fs.WalkDir(walkFS, walkRoot, walkFunc)
}

// CalculateChecksum computes a CRC32 checksum after normalizing the SQL.
// Normalization mimics Flyway:
// - Standardizes newlines to '\n'
// - Removes single line comments (-- and #)
// - Removes block comments (/* */)
// - Collapses whitespace sequences (spaces, tabs, newlines) into a single space
// - Trims leading and trailing spaces
func CalculateChecksum(sql string) string {
	normalized := NormalizeSQLForChecksum(sql)
	crc := crc32.ChecksumIEEE([]byte(normalized))
	// Convert to signed 32-bit integer string representation (Flyway CRC32 is signed)
	return fmt.Sprintf("%d", int32(crc))
}

// NormalizeSQLForChecksum processes the SQL to discard formatting and comments.
func NormalizeSQLForChecksum(sql string) string {
	var sb strings.Builder
	runes := []rune(sql)
	n := len(runes)
	i := 0

	inSingleQuote := false
	inDoubleQuote := false
	inBacktick := false

	var lastChar rune

	for i < n {
		r := runes[i]

		// Handle quotes (don't strip comments/spaces inside quotes)
		if inSingleQuote {
			if r == '\'' {
				// check if escaped
				if i+1 < n && runes[i+1] == '\'' {
					sb.WriteRune('\'')
					sb.WriteRune('\'')
					i += 2
					continue
				}
				inSingleQuote = false
			}
			sb.WriteRune(r)
			lastChar = r
			i++
			continue
		}
		if inDoubleQuote {
			if r == '"' {
				inDoubleQuote = false
			}
			sb.WriteRune(r)
			lastChar = r
			i++
			continue
		}
		if inBacktick {
			if r == '`' {
				inBacktick = false
			}
			sb.WriteRune(r)
			lastChar = r
			i++
			continue
		}

		// Detect Quote starts
		if r == '\'' {
			inSingleQuote = true
			sb.WriteRune(r)
			lastChar = r
			i++
			continue
		}
		if r == '"' {
			inDoubleQuote = true
			sb.WriteRune(r)
			lastChar = r
			i++
			continue
		}
		if r == '`' {
			inBacktick = true
			sb.WriteRune(r)
			lastChar = r
			i++
			continue
		}

		// Check for comments
		if r == '-' && i+1 < n && runes[i+1] == '-' {
			// Single-line comment --
			i += 2
			for i < n && runes[i] != '\n' && runes[i] != '\r' {
				i++
			}
			continue
		}
		if r == '#' {
			// Single-line comment #
			i++
			for i < n && runes[i] != '\n' && runes[i] != '\r' {
				i++
			}
			continue
		}
		if r == '/' && i+1 < n && runes[i+1] == '*' {
			// Block comment /* ... */
			i += 2
			for i < n && !(runes[i] == '*' && i+1 < n && runes[i+1] == '/') {
				i++
			}
			i += 2 // skip */
			continue
		}

		// Handle whitespace normalization
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			if sb.Len() > 0 && lastChar != ' ' {
				sb.WriteRune(' ')
				lastChar = ' '
			}
			i++
			continue
		}

		sb.WriteRune(r)
		lastChar = r
		i++
	}

	return strings.TrimSpace(sb.String())
}

// CalculateSHA256 returns hex string of SHA-256 for integrity checks
func CalculateSHA256(content string) string {
	h := sha256.New()
	h.Write([]byte(content))
	return fmt.Sprintf("%x", h.Sum(nil))
}
