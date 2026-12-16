// Package remote reaches a child gateway on another machine through its
// WebSocket. A Client is a gateway.Child, so a parent mounts it the same way
// as a child in its own process.
//
// The package knows nothing about the network in between: the address can be
// on a private overlay such as Tailscale or NetBird, on a LAN, or on the open
// internet. It signs in with a token the child issued and speaks TLS when the
// address is wss://; which links may go unencrypted is decided by config.
package remote

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"ellie/internal/bus"
	"ellie/internal/protocol"
)

// Config says how to reach a child.
type Config struct {
	URL   string      // the child's WebSocket address, such as wss://lab.example:7420/ws
	Token string      // a sign-in token the child issued
	TLS   *tls.Config // for a wss:// address; nil trusts the system's certificate authorities
}

// connectTimeout bounds how long the connect request may take once the
// WebSocket is open.
const connectTimeout = 10 * time.Second

// maxFrame bounds one incoming frame, as the server does.
const maxFrame = 16 << 20

// errClosed is what a call waiting for an answer gets when the connection
// ends first.
var errClosed = protocol.Errorf(protocol.CodeUnavailable, "the connection to the child gateway ended; check whether the call went through before trying again")

// Client is one connection to a child gateway. Dial opens it; Run reads from
// it until it ends. A Client is never reconnected: when Run returns, the
// parent dials a new one.
type Client struct {
	conn      *websocket.Conn
	instances []string
	events    *bus.Bus

	mu    sync.Mutex
	next  int
	calls map[string]chan protocol.Frame // request ID to the channel its answer goes to

	done chan struct{} // closed when Run stops reading
}

// Dial opens a connection to the child, signs in and completes connect.
func Dial(ctx context.Context, cfg Config) (*Client, error) {
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg.TLS, Proxy: http.ProxyFromEnvironment}}
	conn, resp, err := websocket.Dial(ctx, cfg.URL, &websocket.DialOptions{
		HTTPClient: hc,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + cfg.Token}},
	})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("%s refused the token", cfg.URL)
		}
		return nil, fmt.Errorf("dial %s: %w", cfg.URL, err)
	}
	conn.SetReadLimit(maxFrame)
	c := &Client{
		conn:   conn,
		events: bus.New(0),
		calls:  map[string]chan protocol.Frame{},
		done:   make(chan struct{}),
	}
	if err := c.connect(ctx); err != nil {
		_ = conn.CloseNow()
		return nil, fmt.Errorf("connect to %s: %w", cfg.URL, err)
	}
	return c, nil
}

// connect sends the connect request and reads its answer. Nothing else is
// read yet, so the answer is the first frame to arrive.
func (c *Client) connect(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	params, err := json.Marshal(protocol.ConnectParams{Protocol: protocol.Version})
	if err != nil {
		return err
	}
	if err := c.write(ctx, protocol.NewRequestFrame("connect", protocol.Request{Method: protocol.MethodConnect, Params: params})); err != nil {
		return err
	}
	f, err := c.read(ctx)
	if err != nil {
		return err
	}
	if f.Type != protocol.TypeResponse || f.ID != "connect" {
		return errors.New("the child's first frame did not answer connect")
	}
	if err := f.Err(); err != nil {
		return err
	}
	var res protocol.ConnectResult
	if err := json.Unmarshal(f.Result, &res); err != nil {
		return err
	}
	if len(res.Instances) == 0 {
		return errors.New("the child sent no instance ID; it may be an older version of Ellie")
	}
	c.instances = res.Instances
	return nil
}

// Instances returns the child's instance ID and those of its descendants, as
// the child sent them when the connection opened.
func (c *Client) Instances() []string { return slices.Clone(c.instances) }

// Events streams the child's events until ctx ends. Like the bus it uses, it
// drops events for a subscriber that falls behind.
func (c *Client) Events(ctx context.Context) (<-chan protocol.Event, error) {
	return c.events.Subscribe(ctx, nil).Events(), nil
}

// Call sends one request and waits for its answer. Every error it returns is
// a *protocol.Error.
func (c *Client) Call(ctx context.Context, req protocol.Request) (json.RawMessage, error) {
	answer := make(chan protocol.Frame, 1)
	c.mu.Lock()
	c.next++
	id := strconv.Itoa(c.next)
	c.calls[id] = answer
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.calls, id)
		c.mu.Unlock()
	}()

	if err := c.write(ctx, protocol.NewRequestFrame(id, req)); err != nil {
		return nil, protocol.Errorf(protocol.CodeUnavailable, "send to the child gateway: %v", err)
	}
	select {
	case f := <-answer:
		if err := f.Err(); err != nil {
			return nil, protocol.AsError(err)
		}
		return f.Result, nil
	case <-c.done:
		return nil, errClosed
	case <-ctx.Done():
		return nil, protocol.Errorf(protocol.CodeUnavailable, "no answer from the child gateway: %v", ctx.Err())
	}
}

// Run reads answers and events until ctx ends or the connection fails, then
// closes the connection. It returns nil only when ctx ended.
func (c *Client) Run(ctx context.Context) error {
	defer close(c.done)
	defer func() { _ = c.conn.CloseNow() }()
	for {
		f, err := c.read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("connection lost: %w", err)
		}
		switch f.Type {
		case protocol.TypeEvent:
			c.events.Forward(*f.Event)
		case protocol.TypeResponse:
			c.mu.Lock()
			answer, ok := c.calls[f.ID]
			c.mu.Unlock()
			if ok {
				select {
				case answer <- f:
				default: // a second answer to one request; the first stands
				}
			}
		default:
			return fmt.Errorf("the child sent a %q frame, which a parent never expects", f.Type)
		}
	}
}

func (c *Client) write(ctx context.Context, f protocol.Frame) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return c.conn.Write(ctx, websocket.MessageText, data)
}

func (c *Client) read(ctx context.Context) (protocol.Frame, error) {
	var f protocol.Frame
	_, data, err := c.conn.Read(ctx)
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return f, err
	}
	return f, f.Validate()
}
