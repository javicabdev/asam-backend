package services

import "testing"

func TestIsValidOrderBy(t *testing.T) {
	columns := map[string]bool{"name": true, "state": true}

	tests := []struct {
		orderBy string
		want    bool
	}{
		{"name", true},
		{"name ASC", true},
		{"state desc", true},
		{"", false},
		{"password", false},
		{"name SIDEWAYS", false},
		{"name,state", false},
		{"name ,(SELECT 1)", false},
		{"name ASC, (SELECT 1)", false},
		{"name; DROP TABLE members", false},
		{"NAME", false},
	}

	for _, tt := range tests {
		t.Run(tt.orderBy, func(t *testing.T) {
			if got := isValidOrderBy(tt.orderBy, columns); got != tt.want {
				t.Errorf("isValidOrderBy(%q) = %v, want %v", tt.orderBy, got, tt.want)
			}
		})
	}
}
