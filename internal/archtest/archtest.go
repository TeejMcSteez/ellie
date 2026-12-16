// Package archtest checks the package dependency rules from docs/DESIGN.md,
// section 4. The rules live in rules.go; the test in this package fails the
// build when any non-test file imports a module package it is not allowed to.
//
// archtest imports no other package in this module.
package archtest

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Rules maps a package, written relative to the module root (for example
// "internal/bus"), to the module packages it may import.
type Rules map[string][]string

// Violation is one import, or one package, that breaks the rules.
type Violation struct {
	Pkg    string // importing package, relative to the module root
	Import string // imported package, relative to the module root; "" if Pkg itself is unknown
}

func (v Violation) String() string {
	if v.Import == "" {
		return fmt.Sprintf("%s: package is not listed in the dependency rules", v.Pkg)
	}
	return fmt.Sprintf("%s: must not import %s", v.Pkg, v.Import)
}

// Check compares the module-internal imports of each package with rules and
// returns every violation, sorted. Every package in imports must have an entry
// in rules, so a new package cannot be added without deciding its dependencies.
func Check(imports map[string][]string, rules Rules) []Violation {
	var out []Violation
	for pkg, deps := range imports {
		allowed, ok := rules[pkg]
		if !ok {
			out = append(out, Violation{Pkg: pkg})
			continue
		}
		for _, dep := range deps {
			if !slices.Contains(allowed, dep) {
				out = append(out, Violation{Pkg: pkg, Import: dep})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pkg != out[j].Pkg {
			return out[i].Pkg < out[j].Pkg
		}
		return out[i].Import < out[j].Import
	})
	return out
}

// ModuleImports parses the non-test Go files under root and returns, for each
// package directory, the packages of module it imports. Both are written
// relative to the module root. Directories named testdata, vendor or dist,
// and hidden directories, are skipped.
func ModuleImports(root, module string) (map[string][]string, error) {
	imports := make(map[string][]string)
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "vendor" || name == "dist") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(rel)
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		deps := imports[pkg]
		for _, spec := range f.Imports {
			ip, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			dep, ok := strings.CutPrefix(ip, module+"/")
			if ok && !slices.Contains(deps, dep) {
				deps = append(deps, dep)
			}
		}
		imports[pkg] = deps
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan %s: %w", root, err)
	}
	return imports, nil
}

// ModulePath reads the module path from the go.mod file in root.
func ModulePath(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(data)) {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.TrimSpace(rest), nil
		}
	}
	return "", fmt.Errorf("%s: no module line", filepath.Join(root, "go.mod"))
}
