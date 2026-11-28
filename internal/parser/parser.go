package parser

import (
	"strings"
)

// SQLParser parses and splits SQL migration scripts into individual statements.
type SQLParser struct {
	Placeholders      map[string]string
	PlaceholderPrefix string
	PlaceholderSuffix string
}

// NewSQLParser returns a parser initialized with placeholder mapping.
func NewSQLParser(placeholders map[string]string, prefix, suffix string) *SQLParser {
	if prefix == "" {
		prefix = "${"
	}
	if suffix == "" {
		suffix = "}"
	}
	return &SQLParser{
		Placeholders:      placeholders,
		PlaceholderPrefix: prefix,
		PlaceholderSuffix: suffix,
	}
}

// UnresolvedPlaceholders returns placeholder tokens still present in sql.
// Tokens whose key contains whitespace or quotes are ignored.
func (p *SQLParser) UnresolvedPlaceholders(sql string) []string {
	prefix := p.PlaceholderPrefix
	suffix := p.PlaceholderSuffix
	if prefix == "" || suffix == "" || sql == "" {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	rest := sql
	for {
		i := strings.Index(rest, prefix)
		if i < 0 {
			return out
		}
		rest = rest[i+len(prefix):]
		j := strings.Index(rest, suffix)
		if j < 0 {
			return out
		}
		key := rest[:j]
		rest = rest[j+len(suffix):]
		if key == "" || strings.ContainsAny(key, " \t\r\n\"'`") {
			continue
		}
		token := prefix + key + suffix
		if _, ok := seen[token]; ok {
			continue
		}
		seen[token] = struct{}{}
		out = append(out, token)
	}
}

// ReplacePlaceholders substitutes all placeholders like ${name} with their values.
func (p *SQLParser) ReplacePlaceholders(sql string) string {
	if len(p.Placeholders) == 0 {
		return sql
	}
	for k, v := range p.Placeholders {
		placeholder := p.PlaceholderPrefix + k + p.PlaceholderSuffix
		sql = strings.ReplaceAll(sql, placeholder, v)
	}
	return sql
}

// SplitStatements splits a SQL script into individual statements, handling
// quotes, comments, and dialect-specific delimiters (e.g., DELIMITER, GO).
func (p *SQLParser) SplitStatements(sql string, dialect string) ([]string, error) {
	// First, replace placeholders
	sql = p.ReplacePlaceholders(sql)

	runes := []rune(sql)
	n := len(runes)
	i := 0

	var statements []string
	var currentStatement strings.Builder

	inSingleQuote := false
	inDoubleQuote := false
	inBacktick := false
	inDollarQuote := false
	dollarTag := ""

	currentDelimiter := ";"
	dialect = strings.ToLower(dialect)

	// Helper to check if we are at the start of a line
	isLineStart := true

	for i < n {
		r := runes[i]

		// Handle line start flags
		if r == '\n' || r == '\r' {
			isLineStart = true
		}

		// Handle string literals (skip delimiter checks inside quotes)
		if inSingleQuote {
			if r == '\'' {
				// check if escaped single quote (e.g. '')
				if i+1 < n && runes[i+1] == '\'' {
					currentStatement.WriteRune('\'')
					currentStatement.WriteRune('\'')
					i += 2
					continue
				}
				inSingleQuote = false
			}
			currentStatement.WriteRune(r)
			isLineStart = false
			i++
			continue
		}

		if inDoubleQuote {
			if r == '"' {
				// SQL Server/MySQL might support double quote escapes
				if i+1 < n && runes[i+1] == '"' {
					currentStatement.WriteRune('"')
					currentStatement.WriteRune('"')
					i += 2
					continue
				}
				inDoubleQuote = false
			}
			currentStatement.WriteRune(r)
			isLineStart = false
			i++
			continue
		}

		if inBacktick {
			if r == '`' {
				inBacktick = false
			}
			currentStatement.WriteRune(r)
			isLineStart = false
			i++
			continue
		}

		if inDollarQuote {
			// Check if we hit the closing dollar tag
			tagLen := len(dollarTag)
			if i+tagLen <= n && string(runes[i:i+tagLen]) == dollarTag {
				currentStatement.WriteString(dollarTag)
				inDollarQuote = false
				dollarTag = ""
				isLineStart = false
				i += tagLen
				continue
			}
			currentStatement.WriteRune(r)
			isLineStart = false
			i++
			continue
		}

		// Detect start of comments or quotes
		if r == '\'' {
			inSingleQuote = true
			currentStatement.WriteRune(r)
			isLineStart = false
			i++
			continue
		}
		if r == '"' {
			inDoubleQuote = true
			currentStatement.WriteRune(r)
			isLineStart = false
			i++
			continue
		}
		if r == '`' && dialect == "mysql" {
			inBacktick = true
			currentStatement.WriteRune(r)
			isLineStart = false
			i++
			continue
		}
		if r == '$' && (dialect == "postgres" || dialect == "cockroachdb") {
			if tag, ok := parseDollarTag(runes, i); ok {
				inDollarQuote = true
				dollarTag = tag
				currentStatement.WriteString(tag)
				isLineStart = false
				i += len(tag)
				continue
			}
		}

		// Skip single-line comments (-- or #)
		if r == '-' && i+1 < n && runes[i+1] == '-' {
			i += 2
			for i < n && runes[i] != '\n' && runes[i] != '\r' {
				i++
			}
			continue
		}
		if r == '#' && dialect == "mysql" {
			i++
			for i < n && runes[i] != '\n' && runes[i] != '\r' {
				i++
			}
			continue
		}

		// Skip block comments (/* ... */)
		if r == '/' && i+1 < n && runes[i+1] == '*' {
			i += 2
			for i < n && !(runes[i] == '*' && i+1 < n && runes[i+1] == '/') {
				i++
			}
			i += 2 // skip */
			continue
		}

		// Check for line-level delimiters: DELIMITER (MySQL) or GO (SQL Server)
		if isLineStart {
			// Find end of current line
			lineEnd := i
			for lineEnd < n && runes[lineEnd] != '\n' && runes[lineEnd] != '\r' {
				lineEnd++
			}
			lineText := strings.TrimSpace(string(runes[i:lineEnd]))

			// MySQL DELIMITER command
			if dialect == "mysql" && strings.HasPrefix(strings.ToUpper(lineText), "DELIMITER ") {
				// Parse new delimiter
				newDelim := strings.TrimSpace(lineText[len("DELIMITER "):])
				if newDelim != "" {
					currentDelimiter = newDelim
				}
				i = lineEnd
				isLineStart = true
				continue
			}

			// SQL Server GO command
			if dialect == "sqlserver" && isGoDelimiter(lineText) {
				// Split current statement if it has content
				stmt := strings.TrimSpace(currentStatement.String())
				if stmt != "" {
					statements = append(statements, stmt)
					currentStatement.Reset()
				}
				i = lineEnd
				isLineStart = true
				continue
			}
		}

		// Check for current delimiter
		delimLen := len(currentDelimiter)
		if i+delimLen <= n && string(runes[i:i+delimLen]) == currentDelimiter {
			stmt := strings.TrimSpace(currentStatement.String())
			if stmt != "" {
				statements = append(statements, stmt)
			}
			currentStatement.Reset()
			i += delimLen
			isLineStart = false
			continue
		}

		// Write character to current statement
		currentStatement.WriteRune(r)
		if r != ' ' && r != '\t' && r != '\n' && r != '\r' {
			isLineStart = false
		}
		i++
	}

	// Append last statement if any remains
	stmt := strings.TrimSpace(currentStatement.String())
	if stmt != "" {
		statements = append(statements, stmt)
	}

	return statements, nil
}

func parseDollarTag(runes []rune, startIdx int) (string, bool) {
	n := len(runes)
	if startIdx >= n || runes[startIdx] != '$' {
		return "", false
	}
	i := startIdx + 1
	for i < n {
		r := runes[i]
		if r == '$' {
			return string(runes[startIdx : i+1]), true
		}
		// Characters in the tag must be valid identifier chars
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_') {
			return "", false
		}
		i++
	}
	return "", false
}

// isGoDelimiter checks if a trimmed line is the SQL Server "GO" command.
// Can optionally have a batch execution count (e.g. "GO 2" or "go 10").
func isGoDelimiter(line string) bool {
	line = strings.ToUpper(line)
	if line == "GO" {
		return true
	}
	if strings.HasPrefix(line, "GO ") {
		// Verify remainder is a number
		rem := strings.TrimSpace(line[3:])
		for _, r := range rem {
			if r < '0' || r > '9' {
				return false
			}
		}
		return len(rem) > 0
	}
	return false
}
