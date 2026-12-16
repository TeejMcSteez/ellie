package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"

	"ellie/internal/agent"
	"ellie/internal/bus"
	"ellie/internal/chat"
	"ellie/internal/config"
	"ellie/internal/dispatch"
	"ellie/internal/gateway"
	"ellie/internal/provider"
	"ellie/internal/provider/anthropic"
	"ellie/internal/provider/ollama"
	"ellie/internal/provider/openai"
	"ellie/internal/run"
	"ellie/internal/server"
	"ellie/internal/store"
	"ellie/internal/task"
	"ellie/web"
)

// app is one gateway with everything it needs, listening but not yet running.
type app struct {
	store   *store.Store
	gateway *gateway.Gateway
	server  *server.Server
	ln      net.Listener
	// setupToken is the token printed for signing in, or "" when the
	// gateway already has tokens and no new one was asked for.
	setupToken string
}

// newProviders makes one provider for each entry in cfg.Providers.
func newProviders(cfg config.Config) map[string]provider.Provider {
	out := make(map[string]provider.Provider, len(cfg.Providers))
	for name, p := range cfg.Providers {
		switch p.Kind {
		case config.KindAnthropic:
			out[name] = anthropic.New(anthropic.Config{APIKey: p.APIKey, BaseURL: p.BaseURL})
		case config.KindOpenAI:
			out[name] = openai.New(openai.Config{APIKey: p.APIKey, BaseURL: p.BaseURL})
		case config.KindOllama:
			out[name] = ollama.New(ollama.Config{BaseURL: p.BaseURL})
		}
	}
	return out
}

// newApp opens the gateway's store, connects its services and starts
// listening on cfg.Listen. It makes a setup token if the gateway has no
// tokens yet or newSetup is set. The caller must call run or close.
func newApp(ctx context.Context, cfg config.Config, providers map[string]provider.Provider, newSetup bool, log *slog.Logger) (*app, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	st, err := store.Open(ctx, filepath.Join(cfg.DataDir, "ellie.db"))
	if err != nil {
		return nil, err
	}
	a := &app{store: st}
	if err := a.build(ctx, cfg, providers, newSetup, log); err != nil {
		return nil, errors.Join(err, st.Close())
	}
	return a, nil
}

func (a *app) build(ctx context.Context, cfg config.Config, providers map[string]provider.Provider, newSetup bool, log *slog.Logger) error {
	agents := make(map[string]dispatch.Agent, len(cfg.Agents))
	for name, ac := range cfg.Agents {
		prompt := ac.Prompt
		if prompt == "" {
			prompt = defaultWorkerPrompt
			if name == cfg.Coordinator {
				prompt = defaultCoordinatorPrompt
			}
		}
		agents[name] = dispatch.Agent{
			Spec:   agent.Spec{SystemPrompt: prompt, Model: ac.Model, MaxTurns: ac.MaxTurns, MaxTokens: ac.MaxTokens},
			Runner: agent.Loop{Provider: providers[ac.Provider]},
			Tools:  ac.Tools,
		}
	}

	b := bus.New(0)
	deps := gateway.Deps{
		Bus:   b,
		Chat:  chat.New(a.store, b),
		Tasks: task.New(a.store, b),
		Runs:  run.New(run.Config{Log: log}, b),
	}
	var err error
	deps.Dispatch, err = dispatch.New(
		dispatch.Config{Coordinator: cfg.Coordinator, Agents: agents, Log: log},
		dispatch.Deps{Bus: b, Chat: deps.Chat, Tasks: deps.Tasks, Runs: deps.Runs, Memory: a.store},
	)
	if err != nil {
		return err
	}
	if a.gateway, err = gateway.New(gateway.Config{ID: cfg.ID, Log: log}, deps); err != nil {
		return err
	}

	n, err := a.store.TokenCount(ctx)
	if err != nil {
		return err
	}
	if n == 0 || newSetup {
		a.setupToken = server.NewToken()
	}
	a.server, err = server.New(
		server.Config{GatewayID: cfg.ID, SetupToken: a.setupToken, Log: log},
		server.Deps{Gateway: a.gateway, Tokens: a.store, Assets: web.Assets()},
	)
	if err != nil {
		return err
	}
	if a.ln, err = net.Listen("tcp", cfg.Listen); err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	return nil
}

// run serves until ctx ends or the gateway or server fails, then stops both
// and closes the store.
func (a *app) run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var gwErr, srvErr error
	wg.Go(func() {
		defer cancel()
		gwErr = a.gateway.Run(ctx)
	})
	wg.Go(func() {
		defer cancel()
		srvErr = a.server.Serve(ctx, a.ln)
	})
	wg.Wait()
	return errors.Join(gwErr, srvErr, a.store.Close())
}

// close releases what newApp opened, for an app that will not run.
func (a *app) close() error {
	return errors.Join(a.ln.Close(), a.store.Close())
}
