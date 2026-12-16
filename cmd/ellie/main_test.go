package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ellie/internal/config"
	"ellie/internal/protocol"
	"ellie/internal/provider"
	"ellie/internal/provider/fake"
)

// testEnv returns an env that writes to buffers, reads no environment and
// saves credentials in a temporary directory.
func testEnv(t *testing.T) (env, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	return env{
		stdout:    &out,
		stderr:    new(bytes.Buffer),
		getenv:    func(string) string { return "" },
		credsPath: filepath.Join(t.TempDir(), "cli.json"),
		http:      http.DefaultClient,
	}, &out
}

func TestRunUsage(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantOut string
		wantErr error
	}{
		{name: "no command", args: nil, wantErr: errUsage},
		{name: "version", args: []string{"version"}, wantOut: "dev\n"},
		{name: "unknown command", args: []string{"bogus"}, wantErr: errUsage},
		{name: "login without a token", args: []string{"login"}, wantErr: errUsage},
		{name: "chat without a message", args: []string{"chat", " "}, wantErr: errUsage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, out := testEnv(t)
			err := e.run(t.Context(), tt.args)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("run(%q) error = %v, want %v", tt.args, err, tt.wantErr)
			}
			if got := out.String(); got != tt.wantOut {
				t.Errorf("run(%q) output = %q, want %q", tt.args, got, tt.wantOut)
			}
		})
	}
}

func TestNotSignedIn(t *testing.T) {
	e, _ := testEnv(t)
	if err := e.run(t.Context(), []string{"tasks"}); err == nil || !strings.Contains(err.Error(), "not signed in") {
		t.Errorf("tasks before login: %v, want a not signed in error", err)
	}
}

func TestCredentialsFromEnvironment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli.json")
	if err := saveCredentials(path, credentials{URL: "http://a", Token: "saved"}); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{"ELLIE_TOKEN": "from-env"}
	c, err := loadCredentials(path, func(k string) string { return vars[k] })
	if err != nil || c.URL != "http://a" || c.Token != "from-env" {
		t.Errorf("loadCredentials = %+v, %v; want the saved URL and the token from the environment", c, err)
	}
}

// TestEndToEnd is stage 6's proof: a gateway serving on a real socket, with
// scripted models, is signed in to, chatted with and asked for its tasks
// through the same commands a person runs.
func TestEndToEnd(t *testing.T) {
	cfg := config.Config{
		ID:          "root",
		Listen:      "127.0.0.1:0",
		DataDir:     t.TempDir(),
		Coordinator: "coordinator",
		Agents: map[string]config.Agent{
			"coordinator": {Provider: "c", Model: "m", Tools: []string{"start_task"}},
			"worker":      {Provider: "w", Model: "m", Tools: []string{"update_task"}},
		},
	}
	providers := map[string]provider.Provider{
		"c": fake.New(
			fake.Call("c1", "start_task", `{"title":"Dentist","brief":"Find one open on Saturdays.","agent":"worker"}`),
			fake.Text("I've asked for Saturday dentists."),
			fake.Text("Lakeview has 1:15 PM on Saturday."),
		),
		"w": fake.New(fake.Text("Lakeview Family Dental has 1:15 PM.")),
	}
	a, err := newApp(t.Context(), cfg, func(config.Config) map[string]provider.Provider { return providers }, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if a.setupToken == "" {
		t.Fatal("a new gateway made no setup token")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})

	e, out := testEnv(t)
	url := "http://" + a.ln.Addr().String()
	if err := e.run(t.Context(), []string{"login", "-url", url, a.setupToken}); err != nil {
		t.Fatal(err)
	}
	if err := e.run(t.Context(), []string{"login", "-url", url, a.setupToken}); err == nil {
		t.Error("the setup token worked twice")
	}

	out.Reset()
	if err := e.run(t.Context(), []string{"chat", "-timeout", "10s", "Find", "me", "a", "dentist."}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "I've asked for Saturday dentists.\n" {
		t.Errorf("chat printed %q, want the coordinator's reply", got)
	}

	// The task finishes on its own; wait for it to show as done.
	deadline := time.Now().Add(10 * time.Second)
	for {
		out.Reset()
		if err := e.run(t.Context(), []string{"tasks"}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "done") && strings.Contains(out.String(), "Dentist") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tasks printed %q, want the Dentist task done", out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestChildren checks that the command builds the tree a config describes,
// and that chat and tasks reach a child with -gateway.
func TestChildren(t *testing.T) {
	agents := map[string]config.Agent{"coordinator": {Provider: "p", Model: "m"}}
	work := config.Config{ID: "work", DataDir: t.TempDir(), Coordinator: "coordinator", Agents: agents}
	cfg := config.Config{
		ID:          "root",
		Listen:      "127.0.0.1:0",
		DataDir:     t.TempDir(),
		Coordinator: "coordinator",
		Agents:      agents,
		Children:    []config.Child{{ID: "work", Config: &work}},
	}
	providers := func(c config.Config) map[string]provider.Provider {
		return map[string]provider.Provider{"p": fake.New(fake.Text("Hello from " + c.ID + "."))}
	}
	a, err := newApp(t.Context(), cfg, providers, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})

	e, out := testEnv(t)
	if err := e.run(t.Context(), []string{"login", "-url", "http://" + a.ln.Addr().String(), a.setupToken}); err != nil {
		t.Fatal(err)
	}
	// The child starts alongside the root, so the first tries may find it
	// still down.
	deadline := time.Now().Add(10 * time.Second)
	for {
		out.Reset()
		err := e.run(t.Context(), []string{"tasks", "-gateway", "work"})
		if err == nil {
			break
		}
		if protocol.CodeOf(err) != protocol.CodeUnavailable || time.Now().After(deadline) {
			t.Fatalf("tasks -gateway work: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	out.Reset()
	if err := e.run(t.Context(), []string{"chat", "-gateway", "work", "-timeout", "10s", "Hi"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "Hello from work.\n" {
		t.Errorf("chat -gateway work printed %q, want the child's reply", got)
	}
	for _, target := range []string{"home", "Work!"} {
		if err := e.run(t.Context(), []string{"tasks", "-gateway", target}); err == nil {
			t.Errorf("tasks -gateway %s succeeded, want an error", target)
		}
	}
}
