package device

import "testing"

func TestParseParentPID(t *testing.T) {
	tests := []struct {
		name string
		stat string
		want int
		fail bool
	}{
		{"ordinary", "123 (process) S 45 0", 45, false},
		{"spaces and parentheses", "123 (a ) name (with spaces)) S 45 0", 45, false},
		{"missing close", "123 (process S 45", 0, true},
		{"missing parent", "123 (process) S", 0, true},
		{"invalid parent", "123 (process) S invalid", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseParentPID(tt.stat)
			if (err != nil) != tt.fail || (!tt.fail && got != tt.want) {
				t.Fatalf("parseParentPID(%q) = %d, %v; want %d, error %t", tt.stat, got, err, tt.want, tt.fail)
			}
		})
	}
}
