// Command ellie runs an Ellie gateway and talks to one from the command
// line. How Ellie is built is in docs/ARCHITECTURE.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	iofs "io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	_ "time/tzdata" // so time_zone works where the system has no zone database, as on Windows

	"ellie/internal/chat"
	"ellie/internal/config"
	"ellie/internal/gateway"
	"ellie/internal/protocol"
)

// version is set at build time with -ldflags "-X main.version=<version>".
var version = "dev"

const usage = `usage: ellie <command> [flags]

commands:
  serve     run a gateway (flags: -config, -setup)
  login     sign this command line in to a gateway with its setup token
  chat      send a message to the main conversation and print the reply (flag: -gateway)
  tasks     list recent tasks (flag: -gateway)
  version   print the version and exit

Run "ellie <command> -h" for a command's flags`

var errUsage = errors.New(usage)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	home, _ := os.UserHomeDir() // without a home, login cannot save and says so
	e := env{
		stdout:    os.Stdout,
		stderr:    os.Stderr,
		getenv:    os.Getenv,
		credsPath: filepath.Join(home, ".ellie", "cli.json"),
		http:      http.DefaultClient,
	}
	err := e.run(ctx, os.Args[1:])
	stop()
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
	case errors.Is(err, errUsage):
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	default:
		fmt.Fprintln(os.Stderr, "ellie:", err)
		os.Exit(1)
	}
}

// env is what a command may use from the outside world, so tests can supply
// their own.
type env struct {
	stdout, stderr io.Writer
	getenv         func(string) string
	credsPath      string // where login saves credentials
	http           *http.Client
}

// run executes one command.
func (e env) run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	cmd, args := args[0], args[1:]
	switch cmd {
	case "version":
		_, err := fmt.Fprintln(e.stdout, version)
		return err
	case "serve":
		return e.serve(ctx, args)
	case "login":
		return e.login(ctx, args)
	case "chat":
		return e.chat(ctx, args)
	case "tasks":
		return e.tasks(ctx, args)
	default:
		return fmt.Errorf("unknown command %q\n\n%w", cmd, errUsage)
	}
}

func (e env) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("ellie "+name, flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	return fs
}

// serve runs a gateway until ctx ends. The first time, when there is no
// config file yet, it writes a starter one.
func (e env) serve(ctx context.Context, args []string) error {
	fs := e.flags("serve")
	path := fs.String("config", "ellie.yaml", "the gateway's config file")
	newSetup := fs.Bool("setup", false, "print a new setup token even if someone has signed in before")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch err := config.WriteStarter(*path); {
	case err == nil:
		if _, err := fmt.Fprintf(e.stderr, "Wrote a starter config to %s. It runs both agents on Ollama with the model named in %s.\n", *path, config.StarterModelEnv); err != nil {
			return err
		}
	case !errors.Is(err, iofs.ErrExist):
		return err
	}
	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(e.stderr, nil))
	a, err := newApp(ctx, cfg, newProviders, *newSetup, log)
	if err != nil {
		return err
	}
	url := a.url()
	log.Info("serving", "gateway", cfg.ID, "url", url)
	if !a.tls && reachable(a.ln.Addr()) {
		log.Warn("serving without TLS where other machines can reach it: tokens and conversations cross the network readable unless the network encrypts them, as Tailscale and WireGuard do")
	}
	if a.setupToken != "" {
		if _, err := fmt.Fprintf(e.stderr, "\nSetup token: %s\nSign in from this machine with:\n  ellie login -url %s %s\n\n", a.setupToken, url, a.setupToken); err != nil {
			return errors.Join(err, a.close())
		}
	}
	return a.run(ctx)
}

// login exchanges a setup token for a long-lived token and saves it, or
// with -print prints it for a parent gateway's config instead.
func (e env) login(ctx context.Context, args []string) error {
	fs := e.flags("login")
	url := fs.String("url", "http://"+config.DefaultListen, "the gateway's address")
	ca := fs.String("ca", "", "a PEM file of the only certificates to trust for an https address, for a gateway with its own certificate")
	printToken := fs.Bool("print", false, "print the token instead of saving it, to give to a parent gateway")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("login takes the setup token the gateway printed\n\n%w", errUsage)
	}
	base := strings.TrimRight(*url, "/")
	caPath := *ca
	if caPath != "" {
		if !strings.HasPrefix(base, "https://") {
			return errNoCA
		}
		var err error
		if caPath, err = filepath.Abs(caPath); err != nil {
			return err
		}
	}
	hc, err := httpClient(e.http, caPath)
	if err != nil {
		return err
	}
	token, err := exchangeSetup(ctx, hc, base, fs.Arg(0))
	if err != nil {
		return err
	}
	if *printToken {
		_, err = fmt.Fprintln(e.stdout, token)
		return err
	}
	if err := saveCredentials(e.credsPath, credentials{URL: base, Token: token, CA: caPath}); err != nil {
		return fmt.Errorf("signed in, but could not save the token: %w", err)
	}
	_, err = fmt.Fprintf(e.stdout, "Signed in to %s.\n", base)
	return err
}

// gatewayFlag adds -gateway to fs.
func gatewayFlag(fs *flag.FlagSet) *string {
	return fs.String("gateway", "", "the path of a child gateway to talk to, such as work/research; empty for the one signed in to")
}

// client returns a client for the signed-in gateway's descendant at target.
func (e env) client(target string) (client, error) {
	path := protocol.Path(target)
	if err := path.Validate(); err != nil {
		return client{}, fmt.Errorf("-gateway: %w", err)
	}
	creds, err := loadCredentials(e.credsPath, e.getenv)
	if err != nil {
		return client{}, err
	}
	hc, err := httpClient(e.http, creds.CA)
	return client{creds: creds, http: hc, target: path}, err
}

// chat sends one message to the main conversation and prints the first
// answer that follows it there.
func (e env) chat(ctx context.Context, args []string) error {
	fs := e.flags("chat")
	timeout := fs.Duration("timeout", 5*time.Minute, "how long to wait for the answer")
	target := gatewayFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	text := strings.Join(fs.Args(), " ")
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("chat takes the message to send\n\n%w", errUsage)
	}
	c, err := e.client(*target)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	s, err := c.dial(ctx)
	if err != nil {
		return err
	}
	defer s.close()

	// The answer can arrive before chat.send's own response, so main
	// conversation messages are kept from the moment the message is sent.
	// Events from other gateways in the tree are skipped.
	var seen []chat.Message
	keep := func(ev protocol.Event) {
		var m chat.Message
		if ev.Source == c.target && ev.Topic == chat.TopicMessageCreated && json.Unmarshal(ev.Data, &m) == nil && m.ThreadID == "" {
			seen = append(seen, m)
		}
	}
	id, err := s.send(ctx, gateway.MethodChatSend, gateway.ChatSendParams{Text: text})
	if err != nil {
		return err
	}
	res, err := s.await(ctx, id, keep)
	if err != nil {
		return err
	}
	var sent chat.Message
	if err := json.Unmarshal(res, &sent); err != nil {
		return err
	}
	for {
		for _, m := range seen {
			if m.Author != chat.AuthorUser && m.ID != sent.ID && !m.CreatedAt.Before(sent.CreatedAt) {
				return e.printMessage(m)
			}
		}
		seen = seen[:0]
		f, err := s.read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("no answer within %s; the conversation keeps it when it comes", *timeout)
			}
			return err
		}
		if f.Type == protocol.TypeEvent {
			keep(*f.Event)
		}
	}
}

func (e env) printMessage(m chat.Message) error {
	if m.Author == chat.AuthorSystem {
		_, err := fmt.Fprintf(e.stdout, "(from Ellie) %s\n", m.Text)
		return err
	}
	_, err := fmt.Fprintln(e.stdout, m.Text)
	return err
}

// tasks prints recent tasks, newest first.
func (e env) tasks(ctx context.Context, args []string) error {
	fs := e.flags("tasks")
	limit := fs.Int("limit", 20, "how many tasks to list")
	target := gatewayFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := e.client(*target)
	if err != nil {
		return err
	}
	var res gateway.TaskListResult
	if err := c.call(ctx, gateway.MethodTaskList, gateway.TaskListParams{Limit: *limit}, &res); err != nil {
		return err
	}
	if len(res.Tasks) == 0 {
		_, err := fmt.Fprintln(e.stdout, "No tasks yet.")
		return err
	}
	// A tabwriter buffers everything, so a write error shows up in Flush.
	w := tabwriter.NewWriter(e.stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "STATE\tID\tTITLE")
	for _, t := range res.Tasks {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", t.State, t.ID, t.Title)
	}
	return w.Flush()
}
