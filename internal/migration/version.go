package migration

import (
	"fmt"
	"strconv"
	"strings"
)

// Version represents a dotted/underscore-separated migration version.
// e.g., "1.0", "1_1_2", "2023.10.12.01"
type Version struct {
	Parts []int64
	Raw   string
}

// ParseVersion parses a version string. It normalizes underscores to dots
// and splits the parts, verifying each part is a non-negative integer.
func ParseVersion(s string) (Version, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Version{}, fmt.Errorf("version string cannot be empty")
	}

	// Normalize: replace underscores with dots
	normalized := strings.ReplaceAll(s, "_", ".")
	partsStr := strings.Split(normalized, ".")

	parts := make([]int64, 0, len(partsStr))
	for _, p := range partsStr {
		p = strings.TrimSpace(p)
		if p == "" {
			return Version{}, fmt.Errorf("invalid version format %q: empty part", s)
		}
		val, err := strconv.ParseInt(p, 10, 64)
		if err != nil || val < 0 {
			return Version{}, fmt.Errorf("invalid version part %q in %q: must be a non-negative integer", p, s)
		}
		parts = append(parts, val)
	}

	// Remove trailing zeros to normalize (e.g., 1.0.0 becomes 1)
	// Actually, Flyway treats 1.0.0 and 1 as equal, but we can do that in Compare.
	// We'll keep parts as is, and just handle it in Compare.
	return Version{
		Parts: parts,
		Raw:   s,
	}, nil
}

// Compare compares two versions.
// Returns:
//   -1 if v < other
//    1 if v > other
//    0 if v == other
func (v Version) Compare(other Version) int {
	lenSelf := len(v.Parts)
	lenOther := len(other.Parts)
	maxLen := lenSelf
	if lenOther > maxLen {
		maxLen = lenOther
	}

	for i := 0; i < maxLen; i++ {
		var selfPart, otherPart int64
		if i < lenSelf {
			selfPart = v.Parts[i]
		}
		if i < lenOther {
			otherPart = other.Parts[i]
		}

		if selfPart < otherPart {
			return -1
		} else if selfPart > otherPart {
			return 1
		}
	}

	return 0
}

// String returns the raw representation of the version.
func (v Version) String() string {
	return v.Raw
}
