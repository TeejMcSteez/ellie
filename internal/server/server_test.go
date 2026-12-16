package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"

	"ellie/internal/protocol"
)

// fakeGateway echoes each call's method and params, fails the method "fail"
// with conflict, and publishes whatever is sent on events.
type fakeGateway struct {
	events chan protocol.Event
}

func (g *fakeGateway) Call(_ context.Context, req protocol.Request) (json.RawMessage, error) {
	if req.Method == "fail" {
		return nil, protocol.Errorf(protocol.CodeConflict, "no")
	}
	return json.Marshal(map[string]any{"method": req.Method, "target": req.Target, "params": req.Params})
}

func (g *fakeGateway) Instances() []string { return []string{"inst-1"} }

func (g *fakeGateway) Events(ctx context.Context) (<-chan protocol.Event, error) {
	out := make(chan protocol.Event)
	go func() {
		defer close(out)
		for {
			select {
			case <-ctx.Done():
				return
			case e := <-g.events:
				select {
				case out <- e:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}

type fakeTokens struct {
	mu     sync.Mutex
	hashes map[string]bool
}

func (f *fakeTokens) AddToken(_ context.Context, hash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hashes[hash] = true
	return nil
}

func (f *fakeTokens) HasToken(_ context.Context, hash string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hashes[hash], nil
}

const goodToken = "good-token"

// newTest serves a Server over a fake gateway that knows goodToken and has
// the setup token "setup-1".
func newTest(t *testing.T) (*httptest.Server, *fakeGateway) {
	t.Helper()
	gw := &fakeGateway{events: make(chan protocol.Event)}
	tokens := &fakeTokens{hashes: map[string]bool{HashToken(goodToken): true}}
	s, err := New(Config{GatewayID: "root", SetupToken: "setup-1", Log: slog.New(slog.DiscardHandler)},
		Deps{Gateway: gw, Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, gw
}

// post sends body to path and returns the status and the decoded body.
func post(t *testing.T, ts *httptest.Server, path, token string, header http.Header, body string) (int, map[string]any, *http.Response) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	return resp.StatusCode, out, resp
}

func errCode(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

func TestSetup(t *testing.T) {
	ts, _ := newTest(t)

	if status, body, _ := post(t, ts, "/auth/setup", "", nil, `{"setupToken":"wrong"}`); status != http.StatusUnauthorized {
		t.Fatalf("wrong setup token: status %d, body %v", status, body)
	}
	status, body, resp := post(t, ts, "/auth/setup", "", nil, `{"setupToken":"setup-1"}`)
	if status != http.StatusOK {
		t.Fatalf("setup: status %d, body %v", status, body)
	}
	token, _ := body["token"].(string)
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == CookieName {
			cookie = c
		}
	}
	if token == "" || cookie == nil || cookie.Value != token || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("setup gave token %q and cookie %+v, want the same token in a strict HttpOnly cookie", token, cookie)
	}
	if status, _, _ := post(t, ts, "/auth/setup", "", nil, `{"setupToken":"setup-1"}`); status != http.StatusUnauthorized {
		t.Errorf("second use of the setup token: status %d, want 401", status)
	}
	if status, _, _ := post(t, ts, "/rpc", token, nil, `{"method":"gateway.info"}`); status != http.StatusOK {
		t.Errorf("the new token on /rpc: status %d, want 200", status)
	}
	cookieHeader := http.Header{"Cookie": {CookieName + "=" + token}}
	if status, _, _ := post(t, ts, "/rpc", "", cookieHeader, `{"method":"gateway.info"}`); status != http.StatusOK {
		t.Errorf("the cookie on /rpc: status %d, want 200", status)
	}
}

func TestRPC(t *testing.T) {
	ts, _ := newTest(t)
	evil := http.Header{"Origin": {"https://evil.example"}}
	tests := []struct {
		name       string
		token      string
		header     http.Header
		body       string
		wantStatus int
		wantCode   string
	}{
		{"no token", "", nil, `{"method":"m"}`, 401, "unauthorized"},
		{"unknown token", "nope", nil, `{"method":"m"}`, 401, "unauthorized"},
		{"other site", goodToken, evil, `{"method":"m"}`, 401, "unauthorized"},
		{"unknown field", goodToken, nil, `{"method":"m","bogus":1}`, 400, "bad_request"},
		{"no method", goodToken, nil, `{}`, 400, "bad_request"},
		{"connect", goodToken, nil, `{"method":"connect"}`, 400, "bad_request"},
		{"bad target", goodToken, nil, `{"method":"m","target":"Work"}`, 400, "bad_request"},
		{"call fails", goodToken, nil, `{"method":"fail"}`, 409, "conflict"},
		{"call works", goodToken, nil, `{"method":"m","target":"work","params":{"a":1}}`, 200, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body, _ := post(t, ts, "/rpc", tt.token, tt.header, tt.body)
			if status != tt.wantStatus || errCode(body) != tt.wantCode {
				t.Fatalf("status %d, body %v; want %d with code %q", status, body, tt.wantStatus, tt.wantCode)
			}
			if tt.wantStatus == 200 {
				res, _ := body["result"].(map[string]any)
				if res["method"] != "m" || res["target"] != "work" {
					t.Errorf("result %v, want the call echoed", res)
				}
			}
		})
	}
}

// dial opens a WebSocket connection with goodToken.
func dial(t *testing.T, ts *httptest.Server) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(ts.URL, "http")+"/ws", &websocket.DialOptions{
		HTTPClient: ts.Client(),
		HTTPHeader: http.Header{"Authorization": {"Bearer " + goodToken}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func send(t *testing.T, conn *websocket.Conn, f protocol.Frame) {
	t.Helper()
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(t.Context(), websocket.MessageText, data); err != nil {
		t.Fatal(err)
	}
}

func receive(t *testing.T, conn *websocket.Conn) protocol.Frame {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var f protocol.Frame
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func connect(t *testing.T, conn *websocket.Conn, version int) protocol.Frame {
	t.Helper()
	params, _ := json.Marshal(protocol.ConnectParams{Protocol: version})
	send(t, conn, protocol.NewRequestFrame("c", protocol.Request{Method: protocol.MethodConnect, Params: params}))
	return receive(t, conn)
}

func TestWebSocket(t *testing.T) {
	ts, gw := newTest(t)
	conn := dial(t, ts)

	res := connect(t, conn, protocol.Version)
	var info protocol.ConnectResult
	if err := json.Unmarshal(res.Result, &info); err != nil || res.ID != "c" || info.GatewayID != "root" || info.Protocol != protocol.Version ||
		len(info.Instances) != 1 || info.Instances[0] != "inst-1" {
		t.Fatalf("connect answered %+v (%v)", res, err)
	}

	send(t, conn, protocol.NewRequestFrame("1", protocol.Request{Method: "m", Params: json.RawMessage(`{"x":1}`)}))
	send(t, conn, protocol.NewRequestFrame("2", protocol.Request{Method: "fail"}))
	got := map[string]protocol.Frame{}
	for range 2 {
		f := receive(t, conn)
		got[f.ID] = f
	}
	if f := got["1"]; f.Type != protocol.TypeResponse || f.Error != nil || !bytes.Contains(f.Result, []byte(`"x":1`)) {
		t.Errorf("response 1 = %+v", f)
	}
	if f := got["2"]; f.Error == nil || f.Error.Code != protocol.CodeConflict {
		t.Errorf("response 2 = %+v, want conflict", f)
	}

	gw.events <- protocol.Event{Topic: "task.updated", Seq: 7}
	if f := receive(t, conn); f.Type != protocol.TypeEvent || f.Event.Topic != "task.updated" || f.Event.Seq != 7 {
		t.Errorf("event frame = %+v", f)
	}
}

func TestWebSocketRefusals(t *testing.T) {
	ts, _ := newTest(t)
	url := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"

	t.Run("no token", func(t *testing.T) {
		_, resp, err := websocket.Dial(t.Context(), url, &websocket.DialOptions{HTTPClient: ts.Client()})
		if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("dial without a token: err %v, resp %v; want 401", err, resp)
		}
	})
	t.Run("wrong version", func(t *testing.T) {
		conn := dial(t, ts)
		if f := connect(t, conn, protocol.Version+1); f.Error == nil || f.Error.Code != protocol.CodeBadRequest {
			t.Errorf("connect with a newer version answered %+v, want bad_request", f)
		}
		wantClosed(t, conn, websocket.StatusPolicyViolation)
	})
	t.Run("request before connect", func(t *testing.T) {
		conn := dial(t, ts)
		send(t, conn, protocol.NewRequestFrame("1", protocol.Request{Method: "m"}))
		wantClosed(t, conn, websocket.StatusPolicyViolation)
	})
	t.Run("not a frame", func(t *testing.T) {
		conn := dial(t, ts)
		connect(t, conn, protocol.Version)
		if err := conn.Write(t.Context(), websocket.MessageText, []byte(`{"type":"res"}`)); err != nil {
			t.Fatal(err)
		}
		wantClosed(t, conn, websocket.StatusPolicyViolation)
	})
}

func wantClosed(t *testing.T, conn *websocket.Conn, status websocket.StatusCode) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, _, err := conn.Read(ctx)
	if got := websocket.CloseStatus(err); got != status {
		t.Errorf("read after a bad frame: %v (status %v), want the connection closed with %v", err, got, status)
	}
}

func TestServeStopsWithOpenConnections(t *testing.T) {
	gw := &fakeGateway{events: make(chan protocol.Event)}
	s, err := New(Config{GatewayID: "root", Log: slog.New(slog.DiscardHandler)},
		Deps{Gateway: gw, Tokens: &fakeTokens{hashes: map[string]bool{HashToken(goodToken): true}}})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()

	conn, _, err := websocket.Dial(t.Context(), "ws://"+ln.Addr().String()+"/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + goodToken}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	connect(t, conn, protocol.Version)

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve returned %v, want nil", err)
		}
	case <-time.After(shutdownTimeout + time.Second):
		t.Fatal("Serve did not return after its context ended")
	}
}

func TestNewRequiresDeps(t *testing.T) {
	if _, err := New(Config{}, Deps{}); err == nil {
		t.Error("New with nothing succeeded")
	}
}

func TestSession(t *testing.T) {
	ts, _ := newTest(t)
	if status, _, _ := post(t, ts, "/auth/session", "", nil, `{"token":"nope"}`); status != http.StatusUnauthorized {
		t.Errorf("unknown token: status %d, want 401", status)
	}
	evil := http.Header{"Origin": {"https://evil.example"}}
	if status, _, _ := post(t, ts, "/auth/session", "", evil, `{"token":"`+goodToken+`"}`); status != http.StatusUnauthorized {
		t.Errorf("from another site: status %d, want 401", status)
	}
	status, _, resp := post(t, ts, "/auth/session", "", nil, `{"token":"`+goodToken+`"}`)
	if status != http.StatusOK {
		t.Fatalf("known token: status %d", status)
	}
	if c := resp.Cookies(); len(c) != 1 || c[0].Name != CookieName || c[0].Value != goodToken {
		t.Errorf("cookies = %v, want the token set as %s", c, CookieName)
	}
}

func TestAssets(t *testing.T) {
	assets := fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><title>Ellie</title>")},
		"assets/app.js": {Data: []byte("console.log(1)")},
	}
	s, err := New(Config{GatewayID: "root", Log: slog.New(slog.DiscardHandler)},
		Deps{Gateway: &fakeGateway{}, Tokens: &fakeTokens{hashes: map[string]bool{}}, Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	for path, want := range map[string]string{"/": "<title>Ellie</title>", "/assets/app.js": "console.log"} {
		resp, err := ts.Client().Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), want) {
			t.Errorf("GET %s: %s %q", path, resp.Status, body)
		}
		if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
			t.Errorf("GET %s: Content-Security-Policy = %q", path, csp)
		}
	}
}
