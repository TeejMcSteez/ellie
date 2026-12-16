package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const valid = `
id: root
providers:
  personal: { kind: anthropic, api_key: "${PERSONAL_API_KEY}" }
  local:    { kind: ollama, base_url: http://127.0.0.1:11434 }
agents:
  coordinator: { provider: personal, model: "${COORDINATOR_MODEL}", tools: [start_task, memory_write] }
  worker:      { provider: local, model: small, tools: [update_task], max_turns: 10 }
`

func env(vars map[string]string) Env {
	return func(name string) (string, bool) {
		v, ok := vars[name]
		return v, ok
	}
}

var fullEnv = env(map[string]string{
	"HOME":              "/home/teej",
	"PERSONAL_API_KEY":  "key-1",
	"COORDINATOR_MODEL": "big",
})

func TestParse(t *testing.T) {
	cfg, err := Parse([]byte(valid), fullEnv)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != DefaultListen || cfg.Coordinator != DefaultCoordinator {
		t.Errorf("defaults: listen %q, coordinator %q", cfg.Listen, cfg.Coordinator)
	}
	if want := "/home/teej/.ellie/root"; cfg.DataDir != want {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, want)
	}
	if got := cfg.Providers["personal"].APIKey; got != "key-1" {
		t.Errorf("api_key = %q, want it from the environment", got)
	}
	c := cfg.Agents["coordinator"]
	if c.Model != "big" || len(c.Tools) != 2 {
		t.Errorf("coordinator = %+v", c)
	}
	if w := cfg.Agents["worker"]; w.MaxTurns != 10 || w.Provider != "local" {
		t.Errorf("worker = %+v", w)
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		env  Env
		want []string // each must appear in the error
	}{
		{
			name: "missing variables are all named",
			yaml: valid,
			env:  env(map[string]string{"HOME": "/h"}),
			want: []string{"COORDINATOR_MODEL", "PERSONAL_API_KEY"},
		},
		{
			name: "unknown field",
			yaml: "id: root\nlisten_on: x\n",
			env:  fullEnv,
			want: []string{"listen_on"},
		},
		{
			name: "everything wrong at once",
			yaml: `
providers:
  p: { kind: gemini }
  a: { kind: anthropic }
agents:
  w: { provider: nope, max_turns: -1 }
`,
			env: fullEnv,
			want: []string{
				"id is required",
				`provider p: kind "gemini"`,
				"provider a: api_key is required",
				`no agent named "coordinator"`,
				`agent w: no provider named "nope"`,
				"agent w: model is required",
				"cannot be negative",
			},
		},
		{
			name: "home needed for ~",
			yaml: "id: root\n",
			env:  env(nil),
			want: []string{"HOME is not set"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.yaml), tt.env)
			if err == nil {
				t.Fatal("Parse succeeded, want an error")
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not mention %q", err, w)
				}
			}
		})
	}
}

func TestExpandAddsNoStructure(t *testing.T) {
	vars := map[string]string{"HOME": "/h", "PERSONAL_API_KEY": "k", "COORDINATOR_MODEL": "m\nlisten: 0.0.0.0:1"}
	cfg, err := Parse([]byte(valid), env(vars))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != DefaultListen || cfg.Agents["coordinator"].Model != vars["COORDINATOR_MODEL"] {
		t.Errorf("listen %q, model %q: the variable's value should stay one string", cfg.Listen, cfg.Agents["coordinator"].Model)
	}
}

func TestParseKeepsSecretsOutOfErrors(t *testing.T) {
	_, err := Parse([]byte("id: root\nlisten: \"${SECRET}\"\nbogus: 1\n"), env(map[string]string{"SECRET": "hunter2", "HOME": "/h"}))
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("error = %v, want one that does not contain the secret", err)
	}
}

func TestLoadRelativeDataDir(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ellie.yaml")
	data := "id: root\ndata_dir: data\nproviders: { p: { kind: ollama } }\nagents: { coordinator: { provider: p, model: m } }\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "data"); cfg.DataDir != want {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, want)
	}
}

// TestReadmeExample keeps the README's config example valid.
func TestReadmeExample(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(readme), "```yaml\n")
	example, _, ok2 := strings.Cut(rest, "```")
	if !ok || !ok2 {
		t.Fatal("README has no yaml example")
	}
	anything := func(name string) (string, bool) { return "value-of-" + name, true }
	if _, err := Parse([]byte(example), anything); err != nil {
		t.Errorf("README example: %v", err)
	}
}
