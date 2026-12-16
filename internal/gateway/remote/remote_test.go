package remote

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"ellie/internal/gateway"
	"ellie/internal/protocol"
	"ellie/internal/server"
)

var _ gateway.Child = (*Client)(nil)

const token = "TOKENTOKENTOKENTOKENTOKEN2"

// child is a gateway for the server to serve: it echoes calls, fails the
// method "fail", blocks on "wait" until its context ends, and publishes
// whatever is sent on events.
type child struct {
	events chan protocol.Event
}

func (c *child) Call(ctx context.Context, req protocol.Request) (json.RawMessage, error) {
	switch req.Method {
	case "fail":
		return nil, protocol.Errorf(protocol.CodeConflict, "no")
	case "wait":
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return json.Marshal(req)
}

func (c *child) Events(ctx context.Context) (<-chan protocol.Event, error) {
	out := make(chan protocol.Event)
	go func() {
		defer close(out)
		for {
			select {
			case e := <-c.events:
				out <- e
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

func (c *child) Instances() []string { return []string{"child-1", "grandchild-1"} }

// tokens knows one token.
type tokens struct{}

func (tokens) AddToken(context.Context, string) error { return errors.New("read-only") }
func (tokens) HasToken(_ context.Context, hash string) (bool, error) {
	return hash == server.HashToken(token), nil
}

// serve starts a child gateway's server. It returns the WebSocket address
// and a function that drops every open WebSocket connection, as a network
// failure would.
func serve(t *testing.T) (string, *child, func()) {
	t.Helper()
	c := &child{events: make(chan protocol.Event)}
	srv, err := server.New(server.Config{GatewayID: "lab"}, server.Deps{Gateway: c, Tokens: tokens{}})
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu    sync.Mutex
		conns []net.Conn
	)
	ts := httptest.NewUnstartedServer(srv.Handler())
	ts.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		if state == http.StateHijacked { // WebSockets leave the server's books
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
		}
	}
	ts.Start()
	t.Cleanup(ts.Close)
	drop := func() {
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	}
	return "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws", c, drop
}

// run runs c until the test ends and returns what Run returned.
func run(t *testing.T, c *Client) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	t.Cleanup(cancel)
	return done
}

func TestClient(t *testing.T) {
	url, child, _ := serve(t)
	c, err := Dial(t.Context(), Config{URL: url, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Instances(); len(got) != 2 || got[0] != "child-1" {
		t.Errorf("Instances() = %v, want the child's from connect", got)
	}
	events, err := c.Events(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	run(t, c)

	res, err := c.Call(t.Context(), protocol.Request{Method: "task.list", Target: "research", Params: json.RawMessage(`{"limit":2}`)})
	if err != nil {
		t.Fatal(err)
	}
	var echo protocol.Request
	if err := json.Unmarshal(res, &echo); err != nil || echo.Method != "task.list" || echo.Target != "research" {
		t.Errorf("Call answered %s, want the request echoed", res)
	}
	if _, err := c.Call(t.Context(), protocol.Request{Method: "fail"}); protocol.CodeOf(err) != protocol.CodeConflict {
		t.Errorf("Call(fail) error = %v, want the child's conflict", err)
	}

	// Calls run concurrently over the one connection.
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, err := c.Call(t.Context(), protocol.Request{Method: "x"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()

	child.events <- protocol.Event{Source: "research", Topic: "task.updated", Seq: 7, Data: json.RawMessage(`{}`)}
	select {
	case e := <-events:
		if e.Source != "research" || e.Seq != 7 || e.Topic != "task.updated" {
			t.Errorf("event = %+v, want it as the child sent it", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
}

func TestDialWrongToken(t *testing.T) {
	url, _, _ := serve(t)
	_, err := Dial(t.Context(), Config{URL: url, Token: "WRONG"})
	if err == nil || !strings.Contains(err.Error(), "refused the token") {
		t.Errorf("Dial error = %v, want the token refused", err)
	}
}

func TestConnectionLost(t *testing.T) {
	url, _, drop := serve(t)
	c, err := Dial(t.Context(), Config{URL: url, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	done := run(t, c)
	waiting := make(chan error, 1)
	go func() {
		_, err := c.Call(t.Context(), protocol.Request{Method: "wait"})
		waiting <- err
	}()
	time.Sleep(50 * time.Millisecond) // let the call go out
	drop()

	if err := <-done; err == nil {
		t.Error("Run returned nil when the connection was lost")
	}
	if err := <-waiting; protocol.CodeOf(err) != protocol.CodeUnavailable {
		t.Errorf("waiting call error = %v, want unavailable", err)
	}
	if _, err := c.Call(t.Context(), protocol.Request{Method: "x"}); protocol.CodeOf(err) != protocol.CodeUnavailable {
		t.Errorf("call after the loss: error = %v, want unavailable", err)
	}
}

func TestRunStopsWithContext(t *testing.T) {
	url, _, _ := serve(t)
	c, err := Dial(t.Context(), Config{URL: url, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Run(ctx); err != nil {
		t.Errorf("Run with an ended context = %v, want nil", err)
	}
}
