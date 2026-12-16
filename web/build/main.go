// Command build bundles the web UI's sources in web/src, with React from
// web/third_party, into web/dist, which package web embeds.
//
// Run it from the web directory, as `go generate ./web` does. Its test fails
// when web/dist differs from a fresh build, so CI catches a change to web/src
// that was not rebuilt.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/evanw/esbuild/pkg/api"
)

func main() {
	files, err := bundle()
	if err == nil {
		err = write("dist", files)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "build:", err)
		os.Exit(1)
	}
}

// bundle builds the UI in memory and returns its files by name: index.html,
// app.js and app.css.
func bundle() (map[string][]byte, error) {
	res := api.Build(api.BuildOptions{
		EntryPointsAdvanced: []api.EntryPoint{{InputPath: "src/main.jsx", OutputPath: "app"}},
		NodePaths:           []string{"third_party"},
		Bundle:              true,
		Outdir:              "dist",
		Format:              api.FormatESModule,
		Target:              api.ES2022,
		JSX:                 api.JSXAutomatic,
		Define:              map[string]string{"process.env.NODE_ENV": `"production"`},
		MinifyWhitespace:    true,
		MinifySyntax:        true,
		MinifyIdentifiers:   true,
		LegalComments:       api.LegalCommentsEndOfFile, // keeps React's licence notice
		LogLevel:            api.LogLevelSilent,
	})
	if len(res.Errors) > 0 {
		msgs := api.FormatMessages(res.Errors, api.FormatMessagesOptions{Kind: api.ErrorMessage})
		return nil, errors.New(strings.Join(msgs, ""))
	}

	files := make(map[string][]byte)
	for _, f := range res.OutputFiles {
		files[filepath.Base(f.Path)] = f.Contents
	}
	html, err := os.ReadFile("src/index.html")
	if err != nil {
		return nil, err
	}
	files["index.html"] = html
	return files, nil
}

// write replaces the contents of dir with files.
func write(dir string, files map[string][]byte) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}
