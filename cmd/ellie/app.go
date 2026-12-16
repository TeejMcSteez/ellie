package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"ellie/internal/agent"
	"ellie/internal/bus"
	"ellie/internal/chat"
	"ellie/internal/config"
	"ellie/internal/dispatch"
	"ellie/internal/gateway"
	"ellie/internal/gateway/remote"
	"ellie/internal/provider"
	"ellie/internal/provider/anthropic"
	"ellie/internal/provider/ollama"
	"ellie/internal/provider/openai"
	"ellie/internal/routine"
	"ellie/internal/run"
	"ellie/internal/server"
	"ellie/internal/store"
	"ellie/internal/task"
	"ellie/web"
)

// app is the root gateway, with its children, ready to serve: listening
// but not yet running.
type app struct {
	root   *node
	server *server.Server
	ln     net.Listener
	tls    bool // whether ln serves HTTPS
	// setupToken is the token printed for signing in, or "" when the
	// gateway already has tokens and no new one was asked for.
	setupToken string
}

// providersFunc makes the model providers that one gateway's config names.
// Tests supply fakes.
type providersFunc func(config.Config) map[string]provider.Provider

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

// newApp builds the gateway tree cfg describes and starts listening on
// cfg.Listen. It makes a setup token if the root has no tokens yet or
// newSetup is set. The caller must call run or close.
func newApp(ctx context.Context, cfg config.Config, providers providersFunc, newSetup bool, log *slog.Logger) (*app, error) {
	root, err := newNode(ctx, cfg, cfg.ID, providers, log)
	if err != nil {
		return nil, err
	}
	a := &app{root: root}
	if err := a.listen(ctx, cfg, newSetup, log.With("gateway", cfg.ID)); err != nil {
		return nil, errors.Join(err, root.store.Close())
	}
	return a, nil
}

func (a *app) listen(ctx context.Context, cfg config.Config, newSetup bool, log *slog.Logger) error {
	n, err := a.root.store.TokenCount(ctx)
	if err != nil {
		return err
	}
	if n == 0 || newSetup {
		a.setupToken = server.NewToken()
	}
	a.server, err = server.New(
		server.Config{GatewayID: cfg.ID, SetupToken: a.setupToken, Log: log},
		server.Deps{Gateway: a.root.Gateway, Tokens: a.root.store, Assets: web.Assets()},
	)
	if err != nil {
		return err
	}
	if a.ln, err = net.Listen("tcp", cfg.Listen); err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	if cfg.TLS != nil {
		tc, err := serverTLS(*cfg.TLS)
		if err != nil {
			return errors.Join(err, a.ln.Close())
		}
		a.ln, a.tls = tls.NewListener(a.ln, tc), true
	}
	return nil
}

// url is the address the app serves at.
func (a *app) url() string {
	if a.tls {
		return "https://" + a.ln.Addr().String()
	}
	return "http://" + a.ln.Addr().String()
}

// node is one gateway in this process and the store it owns. It is a
// gateway.Child, so a parent can run it.
type node struct {
	*gateway.Gateway
	store *store.Store
}

// newNode opens cfg's store, connects its services and mounts its children.
// path is the gateway's place in the tree, for its log lines.
func newNode(ctx context.Context, cfg config.Config, path string, providers providersFunc, log *slog.Logger) (*node, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	st, err := store.Open(ctx, filepath.Join(cfg.DataDir, "ellie.db"))
	if err != nil {
		return nil, err
	}
	g, err := newGateway(cfg, st, providers(cfg), log.With("gateway", path))
	if err == nil {
		err = mountChildren(g, cfg, path, providers, log)
	}
	if err != nil {
		return nil, errors.Join(err, st.Close())
	}
	return &node{Gateway: g, store: st}, nil
}

// mountChildren mounts cfg's children on g. The parent builds each one when
// it starts, and again to replace one that failed: an inline child is
// opened in this process, a remote one dialed.
func mountChildren(g *gateway.Gateway, cfg config.Config, path string, providers providersFunc, log *slog.Logger) error {
	for _, c := range cfg.Children {
		var build gateway.NewChild
		if c.Remote != nil {
			rc, err := remoteConfig(*c.Remote)
			if err != nil {
				return fmt.Errorf("child %s: %w", c.ID, err)
			}
			build = func(ctx context.Context) (gateway.Child, error) { return remote.Dial(ctx, rc) }
		} else {
			childCfg, childPath := *c.Config, path+"/"+c.ID
			build = func(ctx context.Context) (gateway.Child, error) {
				return newNode(ctx, childCfg, childPath, providers, log)
			}
		}
		if err := g.Mount(c.ID, build); err != nil {
			return err
		}
	}
	return nil
}

// remoteConfig turns a remote child's entry into what remote.Dial takes.
func remoteConfig(r config.Remote) (remote.Config, error) {
	tc, err := trusting(r.CA)
	if err != nil {
		return remote.Config{}, err
	}
	return remote.Config{URL: wsURL(r.URL), Token: r.Token, TLS: tc}, nil
}

// wsURL is the WebSocket address of the gateway at base, an http or https
// address.
func wsURL(base string) string {
	return "ws" + strings.TrimPrefix(strings.TrimRight(base, "/"), "http") + "/ws"
}

// Run runs the gateway until ctx ends, then closes its store.
func (n *node) Run(ctx context.Context) error {
	return errors.Join(n.Gateway.Run(ctx), n.store.Close())
}

// newGateway connects one gateway's services over st.
func newGateway(cfg config.Config, st *store.Store, providers map[string]provider.Provider, log *slog.Logger) (*gateway.Gateway, error) {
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
		Chat:  chat.New(st, b),
		Tasks: task.New(st, b),
		Runs:  run.New(run.Config{Log: log}, b),
	}
	var err error
	deps.Dispatch, err = dispatch.New(
		dispatch.Config{Coordinator: cfg.Coordinator, Agents: agents, Log: log},
		dispatch.Deps{Bus: b, Chat: deps.Chat, Tasks: deps.Tasks, Runs: deps.Runs, Memory: st},
	)
	if err != nil {
		return nil, err
	}
	loc, err := cfg.Location()
	if err != nil {
		return nil, err
	}
	deps.Routines = routine.New(
		routine.Config{Agents: deps.Dispatch.Workers(), Location: loc, Log: log},
		st, b, gateway.RoutineTasks(deps.Dispatch, deps.Tasks),
	)
	return gateway.New(gateway.Config{ID: cfg.ID, Log: log}, deps)
}

// run serves until ctx ends or the gateway tree or server fails, then stops
// both. Each gateway closes its own store.
func (a *app) run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var gwErr, srvErr error
	wg.Go(func() {
		defer cancel()
		gwErr = a.root.Run(ctx)
	})
	wg.Go(func() {
		defer cancel()
		srvErr = a.server.Serve(ctx, a.ln)
	})
	wg.Wait()
	return errors.Join(gwErr, srvErr)
}

// close releases what newApp opened, for an app that will not run.
func (a *app) close() error {
	return errors.Join(a.ln.Close(), a.root.store.Close())
}
