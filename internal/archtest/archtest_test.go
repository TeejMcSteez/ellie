package archtest

import (
	"path/filepath"
	"slices"
	"testing"
)

// TestModuleFollowsRules is the check that CI relies on.
func TestModuleFollowsRules(t *testing.T) {
	root := filepath.Join("..", "..")
	module, err := ModulePath(root)
	if err != nil {
		t.Fatal(err)
	}
	imports, err := ModuleImports(root, module)
	if err != nil {
		t.Fatal(err)
	}
	if len(imports) == 0 {
		t.Fatal("found no packages; is the root path right?")
	}
	for _, v := range Check(imports, ModuleRules) {
		t.Error(v)
	}
}

func TestCheck(t *testing.T) {
	rules := Rules{
		"internal/bus":      {"internal/protocol"},
		"internal/protocol": {},
	}
	tests := []struct {
		name    string
		imports map[string][]string
		want    []Violation
	}{
		{
			name:    "allowed imports",
			imports: map[string][]string{"internal/bus": {"internal/protocol"}, "internal/protocol": nil},
			want:    nil,
		},
		{
			name:    "upward import",
			imports: map[string][]string{"internal/protocol": {"internal/bus"}},
			want:    []Violation{{Pkg: "internal/protocol", Import: "internal/bus"}},
		},
		{
			name:    "unlisted package",
			imports: map[string][]string{"internal/extra": nil},
			want:    []Violation{{Pkg: "internal/extra"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Check(tt.imports, rules)
			if !slices.Equal(got, tt.want) {
				t.Errorf("Check() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestModuleImports(t *testing.T) {
	imports, err := ModuleImports(filepath.Join("testdata", "mod"), "example.com/mod")
	if err != nil {
		t.Fatal(err)
	}
	got := imports["a"]
	want := []string{"b"}
	if !slices.Equal(got, want) {
		t.Errorf("imports of a = %v, want %v (test files and other modules must be ignored)", got, want)
	}
}
