package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestDistIsCurrent fails when web/dist is not what web/src builds to.
func TestDistIsCurrent(t *testing.T) {
	t.Chdir("..")
	files, err := bundle()
	if err != nil {
		t.Fatal(err)
	}
	if err := compare("dist", files); err != nil {
		t.Fatal(err)
	}
}

// compare reports every file in dir that differs from files, is missing or
// should not be there.
func compare(dir string, files map[string][]byte) error {
	var problems []string
	have, err := fs.Glob(os.DirFS(dir), "*")
	if err != nil {
		return err
	}
	for _, name := range have {
		if _, ok := files[name]; !ok {
			problems = append(problems, name+" should not be there")
		}
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(dir, name))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			problems = append(problems, name+" is missing")
		case err != nil:
			return err
		case !bytes.Equal(got, want):
			problems = append(problems, name+" is out of date")
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return errors.New("web/dist does not match web/src; run `go generate ./web`:\n  " + strings.Join(problems, "\n  "))
	}
	return nil
}
