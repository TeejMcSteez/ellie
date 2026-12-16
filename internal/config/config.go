// Package config loads a gateway's YAML configuration file. Secrets are never
// written in the file: a value such as ${WORK_API_KEY} is read from the
// environment when the file is loaded. config imports nothing else from this
// module; cmd/ellie turns a Config into running services.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// DefaultListen is the address a gateway serves on when the file names none.
// It is loopback, so nothing outside this machine can reach a fresh gateway.
const DefaultListen = "127.0.0.1:7420"

// DefaultCoordinator is the agent that answers the main conversation when the
// file does not name one.
const DefaultCoordinator = "coordinator"

// Provider kinds.
const (
	KindAnthropic = "anthropic" // the Messages API
	KindOpenAI    = "openai"    // any OpenAI-compatible Chat Completions endpoint
	KindOllama    = "ollama"    // Ollama's native chat API
)

var kinds = []string{KindAnthropic, KindOpenAI, KindOllama}

// Config describes one gateway.
type Config struct {
	ID          string              `yaml:"id"`
	Listen      string              `yaml:"listen"`      // host:port; DefaultListen if empty
	TLS         *TLS                `yaml:"tls"`         // nil serves plain HTTP
	DataDir     string              `yaml:"data_dir"`    // ~/.ellie/<id> if empty; relative to the file
	Coordinator string              `yaml:"coordinator"` // DefaultCoordinator if empty
	TimeZone    string              `yaml:"time_zone"`   // routines' zone, such as Europe/Paris; the machine's if empty
	Providers   map[string]Provider `yaml:"providers"`
	Agents      map[string]Agent    `yaml:"agents"`
	Children    []Child             `yaml:"children"`
}

// TLS is the certificate a gateway serves HTTPS with. Paths are relative to
// the config file.
type TLS struct {
	Cert string `yaml:"cert"` // PEM certificate chain
	Key  string `yaml:"key"`  // PEM private key
}

// Child is a gateway this one owns. Exactly one of Inline and Remote is set:
// an inline child runs in this process and is reached only through this
// gateway, so its own listen address is unused; a remote child is a gateway
// serving somewhere else.
type Child struct {
	ID     string  `yaml:"id"`     // its name under this gateway; must match the id in its file
	Inline string  `yaml:"inline"` // its config file; relative to this file
	Remote *Remote `yaml:"remote"`
	Config *Config `yaml:"-"` // an inline child's loaded config; set by Load
}

// Remote says how to reach a child gateway that serves somewhere else.
type Remote struct {
	URL   string `yaml:"url"`   // its address, as given to ellie login: https://host:port
	Token string `yaml:"token"` // a token it issued, such as ${LAB_TOKEN}
	CA    string `yaml:"ca"`    // PEM certificates to trust for it instead of the system's; relative to this file
	// Plaintext allows an http:// URL to a host that is not loopback. Without
	// TLS the token and everything said cross the network readable, so set
	// it only when the network itself encrypts, as Tailscale and WireGuard do.
	Plaintext bool `yaml:"plaintext"`
}

// Provider is one model API the gateway can call.
type Provider struct {
	Kind    string `yaml:"kind"`     // KindAnthropic, KindOpenAI or KindOllama
	APIKey  string `yaml:"api_key"`  // required for anthropic; optional for local servers
	BaseURL string `yaml:"base_url"` // empty means the provider's public default
}

// Agent is one agent the gateway runs. Every agent but the coordinator runs
// tasks.
type Agent struct {
	Provider  string   `yaml:"provider"` // a key of Config.Providers
	Model     string   `yaml:"model"`
	Tools     []string `yaml:"tools"`      // tool names; checked when the gateway starts
	Prompt    string   `yaml:"prompt"`     // system prompt; empty means Ellie's default for the role
	MaxTurns  int      `yaml:"max_turns"`  // model calls per run; 0 means the default
	MaxTokens int      `yaml:"max_tokens"` // output tokens per model call; 0 leaves it to the provider
}

// Env looks up an environment variable, as os.LookupEnv does.
type Env func(name string) (string, bool)

// Load reads the file at path, and its children's files, with values from
// the process environment. A relative data_dir or inline path is taken from
// the directory of the file it is in. It is an error for a file to include
// itself, directly or through its children, or for two gateways in the tree
// to share a data_dir.
func Load(path string) (Config, error) {
	cfg, err := load(path, nil)
	if err != nil {
		return Config{}, err
	}
	if err := checkDataDirs(cfg); err != nil {
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg, nil
}

// load reads one file and, recursively, its children. ancestors are the
// absolute paths of the files that include this one.
func load(path string, ancestors []string) (Config, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	if slices.Contains(ancestors, abs) {
		return Config{}, fmt.Errorf("config %s: includes itself through %s", path, strings.Join(append(ancestors, abs), " -> "))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	cfg, err := Parse(data, os.LookupEnv)
	if err != nil {
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	dir := filepath.Dir(path)
	resolve := func(p *string) {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(dir, *p)
		}
	}
	resolve(&cfg.DataDir)
	if cfg.TLS != nil {
		resolve(&cfg.TLS.Cert)
		resolve(&cfg.TLS.Key)
	}
	ancestors = append(slices.Clip(ancestors), abs)
	for i := range cfg.Children {
		c := &cfg.Children[i]
		if c.Remote != nil {
			resolve(&c.Remote.CA)
			continue
		}
		resolve(&c.Inline)
		child, err := load(c.Inline, ancestors)
		if err != nil {
			return Config{}, err
		}
		if child.ID != c.ID {
			return Config{}, fmt.Errorf("config %s: child %s: its file %s has id %q; the two must match", path, c.ID, c.Inline, child.ID)
		}
		c.Config = &child
	}
	return cfg, nil
}

// checkDataDirs returns an error if two gateways in cfg's tree share a
// data_dir, as two children with the same ID and the default data_dir would.
func checkDataDirs(cfg Config) error {
	owner := map[string]string{} // data_dir to the path of the gateway using it
	var errs []error
	var walk func(cfg Config, path string)
	walk = func(cfg Config, path string) {
		if other, ok := owner[cfg.DataDir]; ok {
			errs = append(errs, fmt.Errorf("gateways %s and %s both use data_dir %s; give one its own", other, path, cfg.DataDir))
		} else {
			owner[cfg.DataDir] = path
		}
		for _, c := range cfg.Children {
			if c.Config != nil { // a remote child keeps its data elsewhere
				walk(*c.Config, path+"/"+c.ID)
			}
		}
	}
	walk(cfg, cfg.ID)
	return errors.Join(errs...)
}

// Parse decodes a configuration, expands ${NAME} from env, fills in defaults
// and checks the result. An unknown field is an error, so a misspelt key is
// not silently ignored. A data_dir starting with ~/ is taken from $HOME.
func Parse(data []byte, env Env) (Config, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return Config{}, err
	}
	if err := expand(&doc, env); err != nil {
		return Config{}, err
	}
	// Expansion works on the parsed tree, so a value from the environment can
	// never add YAML structure. Re-encoding lets the strict decoder check it.
	expanded, err := yaml.Marshal(&doc)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(expanded))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, err
	}
	if err := cfg.setDefaults(env); err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// expand replaces ${NAME} in every scalar value under n. Every variable that
// is not set is named in the error; values are never included in it.
func expand(n *yaml.Node, env Env) error {
	var missing []string
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode {
			n.Value = envRef.ReplaceAllStringFunc(n.Value, func(ref string) string {
				name := envRef.FindStringSubmatch(ref)[1]
				v, ok := env(name)
				if !ok {
					missing = append(missing, name)
				}
				return v
			})
			return
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(n)
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("environment variables not set: %s", strings.Join(slices.Compact(missing), ", "))
	}
	return nil
}

func (c *Config) setDefaults(env Env) error {
	if c.Listen == "" {
		c.Listen = DefaultListen
	}
	if c.Coordinator == "" {
		c.Coordinator = DefaultCoordinator
	}
	if c.DataDir == "" && c.ID != "" {
		c.DataDir = "~/.ellie/" + c.ID
	}
	if rest, ok := strings.CutPrefix(c.DataDir, "~/"); ok {
		home, ok := env("HOME")
		if !ok || home == "" {
			return errors.New("data_dir starts with ~/ but HOME is not set")
		}
		c.DataDir = filepath.Join(home, rest)
	}
	return nil
}

// Validate checks what can be checked without starting anything. Tool names
// and the gateway ID's format are checked by the packages that use them.
func (c Config) Validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if c.ID == "" {
		add("id is required")
	}
	if c.Listen == "" {
		add("listen is required")
	}
	if c.DataDir == "" {
		add("data_dir is required")
	}
	for _, name := range slices.Sorted(maps.Keys(c.Providers)) {
		p := c.Providers[name]
		switch {
		case !slices.Contains(kinds, p.Kind):
			add("provider %s: kind %q is not one of %s", name, p.Kind, strings.Join(kinds, ", "))
		case p.Kind == KindAnthropic && p.APIKey == "":
			add("provider %s: api_key is required", name)
		}
	}
	if _, ok := c.Agents[c.Coordinator]; !ok {
		add("agents: no agent named %q to be the coordinator", c.Coordinator)
	}
	for _, name := range slices.Sorted(maps.Keys(c.Agents)) {
		a := c.Agents[name]
		if strings.Contains(name, "/") {
			add("agent %s: a name cannot contain /, which joins a gateway's path to an agent's name", name)
		}
		if _, ok := c.Providers[a.Provider]; !ok {
			add("agent %s: no provider named %q", name, a.Provider)
		}
		if a.Model == "" {
			add("agent %s: model is required", name)
		}
		if a.MaxTurns < 0 || a.MaxTokens < 0 {
			add("agent %s: max_turns and max_tokens cannot be negative", name)
		}
	}
	ids := map[string]bool{}
	for i, child := range c.Children {
		switch {
		case child.ID == "":
			add("children[%d]: id is required", i)
		case ids[child.ID]:
			add("children: two are named %q", child.ID)
		}
		ids[child.ID] = true
		switch {
		case (child.Inline == "") == (child.Remote == nil):
			add("child %s: set one of inline and remote", child.ID)
		case child.Remote != nil:
			if err := child.Remote.validate(); err != nil {
				add("child %s: %w", child.ID, err)
			}
		}
	}
	if c.TLS != nil && (c.TLS.Cert == "" || c.TLS.Key == "") {
		add("tls: cert and key are both required")
	}
	if _, err := c.Location(); err != nil {
		add("%w", err)
	}
	return errors.Join(errs...)
}

// Location returns the time zone routines' schedules are read in: TimeZone,
// or the machine's own zone if it is empty.
func (c Config) Location() (*time.Location, error) {
	if c.TimeZone == "" {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(c.TimeZone)
	if err != nil {
		return nil, fmt.Errorf("time_zone %q is not a zone name such as America/New_York", c.TimeZone)
	}
	return loc, nil
}

// validate checks the address and token, and that the link is encrypted
// unless it stays on this machine or the file says the network does it.
func (r Remote) validate() error {
	u, err := url.Parse(r.URL)
	switch {
	case err != nil:
		return fmt.Errorf("remote url: %w", err)
	case (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		return fmt.Errorf("remote url %q: give the gateway's address, such as https://lab.example:7420", r.URL)
	case r.Token == "":
		return errors.New("remote token is required")
	case u.Scheme == "http" && !r.Plaintext && !loopback(u.Hostname()):
		return fmt.Errorf("remote url %s is not encrypted: use https, or set plaintext: true if the network between encrypts (Tailscale, WireGuard)", r.URL)
	case u.Scheme == "http" && r.CA != "":
		return errors.New("remote ca applies to https only")
	}
	return nil
}

// loopback reports whether host names this machine.
func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}
