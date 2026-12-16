package web

import (
	"io/fs"
	"testing"
)

func TestAssets(t *testing.T) {
	for _, name := range []string{"index.html", "app.js", "app.css"} {
		if _, err := fs.Stat(Assets(), name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
