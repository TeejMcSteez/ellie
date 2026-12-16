package protocol

import (
	"strings"
	"testing"
)

func TestValidID(t *testing.T) {
	tests := []struct {
		id   string
		want bool
	}{
		{"work", true},
		{"lab-2", true},
		{"a", true},
		{strings.Repeat("a", 64), true},
		{"", false},
		{strings.Repeat("a", 65), false},
		{"-work", false},
		{"work-", false},
		{"Work", false},
		{"work/research", false},
		{"wörk", false},
		{"work_2", false},
	}
	for _, tt := range tests {
		if got := ValidID(tt.id); got != tt.want {
			t.Errorf("ValidID(%q) = %v, want %v", tt.id, got, tt.want)
		}
	}
}

func TestPathValidate(t *testing.T) {
	tests := []struct {
		path    Path
		wantErr bool
	}{
		{"", false},
		{"work", false},
		{"work/research", false},
		{"/work", true},
		{"work/", true},
		{"work//research", true},
		{"work/Research", true},
		{Path(strings.Repeat("a/", MaxDepth-1) + "a"), false},
		{Path(strings.Repeat("a/", MaxDepth) + "a"), true},
	}
	for _, tt := range tests {
		err := tt.path.Validate()
		if (err != nil) != tt.wantErr {
			t.Errorf("Path(%q).Validate() = %v, want error: %v", tt.path, err, tt.wantErr)
		}
	}
}

func TestPathSplit(t *testing.T) {
	tests := []struct {
		path     Path
		wantHead string
		wantRest Path
	}{
		{"", "", ""},
		{"work", "work", ""},
		{"work/research", "work", "research"},
		{"a/b/c", "a", "b/c"},
	}
	for _, tt := range tests {
		head, rest := tt.path.Split()
		if head != tt.wantHead || rest != tt.wantRest {
			t.Errorf("Path(%q).Split() = %q, %q; want %q, %q", tt.path, head, rest, tt.wantHead, tt.wantRest)
		}
	}
}

func TestPathPrefix(t *testing.T) {
	tests := []struct {
		path Path
		id   string
		want Path
	}{
		{"", "work", "work"},
		{"research", "work", "work/research"},
		{"b/c", "a", "a/b/c"},
	}
	for _, tt := range tests {
		if got := tt.path.Prefix(tt.id); got != tt.want {
			t.Errorf("Path(%q).Prefix(%q) = %q, want %q", tt.path, tt.id, got, tt.want)
		}
	}
}

func TestPathChild(t *testing.T) {
	tests := []struct {
		path Path
		id   string
		want Path
	}{
		{"", "work", "work"},
		{"work", "lab", "work/lab"},
		{"a/b", "c", "a/b/c"},
	}
	for _, tt := range tests {
		if got := tt.path.Child(tt.id); got != tt.want {
			t.Errorf("Path(%q).Child(%q) = %q, want %q", tt.path, tt.id, got, tt.want)
		}
	}
}
