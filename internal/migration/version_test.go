package migration

import (
	"testing"
)

func TestParseVersion(t *testing.T) {
	tests := []struct {
		input   string
		want    []int64
		wantErr bool
	}{
		{"1", []int64{1}, false},
		{"1.2.3", []int64{1, 2, 3}, false},
		{"1_2_3", []int64{1, 2, 3}, false},
		{"2023.10.12.01", []int64{2023, 10, 12, 1}, false},
		{" 1.2 ", []int64{1, 2}, false},
		{"", nil, true},
		{"1..2", nil, true},
		{"1.-2", nil, true},
		{"1.a", nil, true},
		{"v1.2", nil, true},
	}

	for _, tt := range tests {
		got, err := ParseVersion(tt.input)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseVersion(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
			continue
		}
		if !tt.wantErr {
			if len(got.Parts) != len(tt.want) {
				t.Errorf("ParseVersion(%q) got parts %v, want %v", tt.input, got.Parts, tt.want)
				continue
			}
			for i, v := range got.Parts {
				if v != tt.want[i] {
					t.Errorf("ParseVersion(%q) got parts[%d] = %d, want %d", tt.input, i, v, tt.want[i])
				}
			}
		}
	}
}

func TestVersionCompare(t *testing.T) {
	tests := []struct {
		v1   string
		v2   string
		want int
	}{
		{"1", "1", 0},
		{"1.0", "1", 0},
		{"1.0.0", "1", 0},
		{"1", "1.0.0", 0},
		{"1.1", "1.2", -1},
		{"1.2", "1.1", 1},
		{"1.2", "1.2.0", 0},
		{"1.2.1", "1.2", 1},
		{"1.10.0", "1.2.0", 1},
		{"1.2.0", "1.10.0", -1},
		{"2023.10.12", "2023.10.11", 1},
	}

	for _, tt := range tests {
		ver1, err := ParseVersion(tt.v1)
		if err != nil {
			t.Fatalf("failed to parse %q: %v", tt.v1, err)
		}
		ver2, err := ParseVersion(tt.v2)
		if err != nil {
			t.Fatalf("failed to parse %q: %v", tt.v2, err)
		}

		got := ver1.Compare(ver2)
		if got != tt.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", tt.v1, tt.v2, got, tt.want)
		}
	}
}
