package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/coder/websocket"

	"ellie/internal/protocol"
	"ellie/internal/server"
)

// credentials say which gateway the command line talks to and how it signs
// in. login saves them; ELLIE_URL and ELLIE_TOKEN override the saved ones.
type credentials struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	CA    string `json:"ca,omitempty"` // the only certificates to trust for URL; empty trusts the system's
}

// loadCredentials reads the saved credentials, if any, and applies the
// environment over them.
func loadCredentials(path string, getenv func(string) string) (credentials, error) {
	var c credentials
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return c, err
	default:
		if err := json.Unmarshal(data, &c); err != nil {
			return c, fmt.Errorf("%s: %w", path, err)
		}
	}
	if v := getenv("ELLIE_URL"); v != "" {
		c.URL = v
	}
	if v := getenv("ELLIE_TOKEN"); v != "" {
		c.Token = v
	}
	if c.URL == "" || c.Token == "" {
		return c, errors.New("not signed in: run ellie login with the setup token the gateway printed")
	}
	return c, nil
}

// saveCredentials writes c where only this user can read it.
func saveCredentials(path string, c credentials) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

// client calls one gateway.
type client struct {
	creds  credentials
	http   *http.Client
	target protocol.Path // the gateway to talk to, relative to the one signed in to
}

// exchangeSetup trades a setup token for a long-lived token.
func exchangeSetup(ctx context.Context, hc *http.Client, url, setupToken string) (string, error) {
	var res server.SetupResult
	if err := postJSON(ctx, hc, url+"/auth/setup", "", server.SetupParams{SetupToken: setupToken}, &res); err != nil {
		return "", err
	}
	return res.Token, nil
}

// call makes one call through POST /rpc and decodes its result into out.
func (c client) call(ctx context.Context, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	var res server.RPCResult
	if err := postJSON(ctx, c.http, c.creds.URL+"/rpc", c.creds.Token, server.RPCRequest{Method: method, Target: c.target, Params: raw}, &res); err != nil {
		return err
	}
	return json.Unmarshal(res.Result, out)
}

// postJSON posts body and decodes the answer into out, or returns the
// *protocol.Error the gateway answered with.
func postJSON(ctx context.Context, hc *http.Client, url, token string, body, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err = io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error *protocol.Error `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != nil {
			return e.Error
		}
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	return json.Unmarshal(data, out)
}

// session is an open WebSocket connection that has completed connect.
type session struct {
	conn   *websocket.Conn
	next   int
	target protocol.Path // where requests after connect go
}

// dial opens a connection and sends connect.
func (c client) dial(ctx context.Context) (*session, error) {
	conn, _, err := websocket.Dial(ctx, wsURL(c.creds.URL), &websocket.DialOptions{
		HTTPClient: c.http,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + c.creds.Token}},
	})
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(16 << 20)
	s := &session{conn: conn}
	id, err := s.send(ctx, protocol.MethodConnect, protocol.ConnectParams{Protocol: protocol.Version})
	if err == nil {
		_, err = s.await(ctx, id, nil)
	}
	if err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	s.target = c.target
	return s, nil
}

// send sends a request and returns its ID.
func (s *session) send(ctx context.Context, method string, params any) (string, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return "", err
	}
	s.next++
	id := fmt.Sprint(s.next)
	data, err := json.Marshal(protocol.NewRequestFrame(id, protocol.Request{Method: method, Target: s.target, Params: raw}))
	if err != nil {
		return "", err
	}
	return id, s.conn.Write(ctx, websocket.MessageText, data)
}

// await reads frames until the response to request id, passing every event
// it reads on the way to onEvent, and returns the response's result.
func (s *session) await(ctx context.Context, id string, onEvent func(protocol.Event)) (json.RawMessage, error) {
	for {
		f, err := s.read(ctx)
		if err != nil {
			return nil, err
		}
		switch {
		case f.Type == protocol.TypeEvent && onEvent != nil:
			onEvent(*f.Event)
		case f.Type == protocol.TypeResponse && f.ID == id:
			return f.Result, f.Err()
		}
	}
}

func (s *session) read(ctx context.Context) (protocol.Frame, error) {
	var f protocol.Frame
	_, data, err := s.conn.Read(ctx)
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return f, err
	}
	return f, f.Validate()
}

func (s *session) close() { _ = s.conn.Close(websocket.StatusNormalClosure, "") }
