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
			name: "remote children and tls",
			yaml: valid + `
tls: { cert: c.pem }
children:
  - { id: both, inline: b.yaml, remote: { url: "https://b:7420", token: t } }
  - { id: neither }
  - { id: ws, remote: { url: "ws://lab:7420/ws", token: t } }
  - { id: notoken, remote: { url: "https://lab:7420" } }
  - { id: open, remote: { url: "http://192.168.1.20:7420", token: t } }
  - { id: ca, remote: { url: "http://127.0.0.1:7420", token: t, ca: ca.pem } }
`,
			env: fullEnv,
			want: []string{
				"child both: set one of inline and remote",
				"child neither: set one of inline and remote",
				`child ws: remote url "ws://lab:7420/ws": give the gateway's address`,
				"child notoken: remote token is required",
				"child open: remote url http://192.168.1.20:7420 is not encrypted",
				"child ca: remote ca applies to https only",
				"tls: cert and key are both required",
			},
		},
		{
			name: "unknown time zone",
			yaml: valid + "time_zone: Mars/Olympus\n",
			env:  fullEnv,
			want: []string{`time_zone "Mars/Olympus"`},
		},
		{
			name: "agent name with a slash",
			yaml: valid + "  lab/worker: { provider: local, model: small }\n",
			env:  fullEnv,
			want: []string{"agent lab/worker: a name cannot contain /"},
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

// TestGuideExample keeps the guide's first config example valid.
func TestGuideExample(t *testing.T) {
	guide, err := os.ReadFile("../../docs/GUIDE.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(guide), "```yaml\n")
	example, _, ok2 := strings.Cut(rest, "```")
	if !ok || !ok2 {
		t.Fatal("the guide has no yaml example")
	}
	anything := func(name string) (string, bool) { return "value-of-" + name, true }
	if _, err := Parse([]byte(example), anything); err != nil {
		t.Errorf("the guide's example: %v", err)
	}
}

// gatewayYAML returns a minimal valid config for gateway id with extra
// appended.
func gatewayYAML(id, extra string) string {
	return "id: " + id + `
providers: { local: { kind: ollama } }
agents: { coordinator: { provider: local, model: small } }
` + extra
}

// writeFiles writes name-to-content files into a new directory and returns it.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoadChildren(t *testing.T) {
	t.Setenv("HOME", "/home/teej")
	dir := writeFiles(t, map[string]string{
		"root.yaml":     gatewayYAML("root", "data_dir: data/root\nchildren: [{ id: work, inline: sub/work.yaml }]\n"),
		"research.yaml": gatewayYAML("research", "data_dir: data/research\n"),
	})
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	work := gatewayYAML("work", "children: [{ id: research, inline: ../research.yaml }]\n")
	if err := os.WriteFile(filepath.Join(dir, "sub", "work.yaml"), []byte(work), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(filepath.Join(dir, "root.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	w := cfg.Children[0].Config
	if w == nil || w.ID != "work" || w.DataDir != "/home/teej/.ellie/work" {
		t.Fatalf("work = %+v", w)
	}
	r := w.Children[0].Config
	if r == nil || r.ID != "research" || r.DataDir != filepath.Join(dir, "data", "research") {
		t.Fatalf("research = %+v, want its data_dir taken from its own file's folder", r)
	}
}

func TestParseRemoteLinks(t *testing.T) {
	for _, url := range []string{
		"https://lab.example:7420",
		"http://127.0.0.1:7420",
		"http://[::1]:7420",
		"http://localhost:7420",
	} {
		yaml := valid + "children: [{ id: lab, remote: { url: \"" + url + "\", token: t } }]\n"
		if _, err := Parse([]byte(yaml), fullEnv); err != nil {
			t.Errorf("%s: %v", url, err)
		}
	}
	yaml := valid + "children: [{ id: lab, remote: { url: \"http://lab.tailnet:7420\", token: t, plaintext: true } }]\n"
	if _, err := Parse([]byte(yaml), fullEnv); err != nil {
		t.Errorf("plaintext link: %v", err)
	}
}

func TestLoadRemote(t *testing.T) {
	t.Setenv("HOME", "/home/teej")
	dir := writeFiles(t, map[string]string{
		"a.yaml": gatewayYAML("a", "tls: { cert: tls/c.pem, key: /etc/k.pem }\nchildren: [{ id: lab, remote: { url: \"https://lab:7420\", token: t, ca: lab.pem } }]\n"),
	})
	cfg, err := Load(filepath.Join(dir, "a.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TLS.Cert != filepath.Join(dir, "tls", "c.pem") || cfg.TLS.Key != "/etc/k.pem" {
		t.Errorf("tls = %+v, want the cert taken from the file's folder", cfg.TLS)
	}
	lab := cfg.Children[0]
	if lab.Config != nil || lab.Remote.CA != filepath.Join(dir, "lab.pem") {
		t.Errorf("lab = %+v, want no config and the ca taken from the file's folder", lab)
	}
}

func TestLoadChildrenErrors(t *testing.T) {
	t.Setenv("HOME", "/home/teej")
	tests := []struct {
		name  string
		files map[string]string // loaded from a.yaml
		want  string
	}{
		{
			name: "includes itself",
			files: map[string]string{
				"a.yaml": gatewayYAML("a", "children: [{ id: b, inline: b.yaml }]\n"),
				"b.yaml": gatewayYAML("b", "children: [{ id: a, inline: ./a.yaml }]\n"),
			},
			want: "includes itself",
		},
		{
			name:  "IDs differ",
			files: map[string]string{"a.yaml": gatewayYAML("a", "children: [{ id: work, inline: b.yaml }]\n"), "b.yaml": gatewayYAML("b", "")},
			want:  `has id "b"`,
		},
		{
			name: "shared data_dir",
			files: map[string]string{
				"a.yaml":        gatewayYAML("a", "children: [{ id: work, inline: work.yaml }, { id: home, inline: home.yaml }]\n"),
				"work.yaml":     gatewayYAML("work", "children: [{ id: research, inline: research.yaml }]\n"),
				"home.yaml":     gatewayYAML("home", "children: [{ id: research, inline: research.yaml }]\n"),
				"research.yaml": gatewayYAML("research", ""),
			},
			want: "a/work/research and a/home/research both use data_dir /home/teej/.ellie/research",
		},
		{
			name:  "missing file",
			files: map[string]string{"a.yaml": gatewayYAML("a", "children: [{ id: work, inline: nope.yaml }]\n")},
			want:  "nope.yaml",
		},
		{
			name:  "children checked",
			files: map[string]string{"a.yaml": gatewayYAML("a", "children: [{ id: work, inline: b.yaml }, { id: work }, { inline: c.yaml }]\n")},
			want:  `two are named "work"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeFiles(t, tt.files)
			_, err := Load(filepath.Join(dir, "a.yaml"))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Load error = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}
