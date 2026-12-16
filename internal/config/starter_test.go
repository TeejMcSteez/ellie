package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

var starterEnv = env(map[string]string{
	"HOME":              "/home/teej",
	StarterModelEnv:     "small",
	"ANTHROPIC_API_KEY": "key-1",
	"OPENAI_API_KEY":    "key-2",
	"LAB_TOKEN":         "token-1",
})

// uncommented returns the starter file with every commented-out setting
// switched on.
func uncommented() []byte {
	return regexp.MustCompile(`(?m)^(\s*)# `).ReplaceAll(starter, []byte("$1"))
}

func TestStarter(t *testing.T) {
	tests := []struct {
		name          string
		yaml          []byte
		wantProviders int
	}{
		{name: "as written", yaml: starter, wantProviders: 1},
		{name: "with every extra switched on", yaml: uncommented(), wantProviders: 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Parse(tt.yaml, starterEnv)
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Providers) != tt.wantProviders {
				t.Errorf("%d providers, want %d", len(cfg.Providers), tt.wantProviders)
			}
			// The commented-out values are the defaults, so switching them
			// on changes nothing.
			if cfg.Listen != DefaultListen || cfg.Coordinator != DefaultCoordinator || cfg.DataDir != "/home/teej/.ellie/root" {
				t.Errorf("listen %q, coordinator %q, data_dir %q", cfg.Listen, cfg.Coordinator, cfg.DataDir)
			}
			if got := cfg.Agents["worker"].Model; got != "small" {
				t.Errorf("worker model = %q, want it from %s", got, StarterModelEnv)
			}
		})
	}
}

func TestWriteStarter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "ellie.yaml")
	if err := WriteStarter(path); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != string(starter) {
		t.Errorf("wrote %q, want the starter file", data)
	}
	if err := os.WriteFile(path, []byte("id: mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteStarter(path); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second WriteStarter error = %v, want fs.ErrExist", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "id: mine\n" {
		t.Errorf("WriteStarter replaced an existing file: %q", data)
	}
}
