// Package server is a gateway's HTTP transport. It serves the protocol over
// WebSocket at /ws and as plain JSON at POST /rpc, signs people in with
// tokens, and serves the web UI's files. It knows
// the gateway only through the small Gateway interface, so it imports no
// package that does the gateway's work.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"ellie/internal/protocol"
)

// Gateway is what the server serves. *gateway.Gateway implements it.
type Gateway interface {
	Call(ctx context.Context, req protocol.Request) (json.RawMessage, error)
	Events(ctx context.Context) (<-chan protocol.Event, error)
	Instances() []string // sent in the connect answer
}

// Tokens is where hashes of sign-in tokens are kept. *store.Store implements it.
type Tokens interface {
	AddToken(ctx context.Context, hash string) error
	HasToken(ctx context.Context, hash string) (bool, error)
}

// Config configures a Server.
type Config struct {
	GatewayID string // answered to connect requests
	// SetupToken, if not empty, can be exchanged once at POST /auth/setup for
	// a long-lived token. The caller makes it with NewToken and shows it to
	// the person running the gateway.
	SetupToken string
	Log        *slog.Logger // nil means slog.Default()
}

// Deps are what a Server needs.
type Deps struct {
	Gateway Gateway
	Tokens  Tokens
	Assets  fs.FS // the web UI's files, with index.html at the root; nil serves no UI
}

// shutdownTimeout bounds how long Serve waits for open requests once its
// context ends. WebSocket connections are closed rather than waited for.
const shutdownTimeout = 5 * time.Second

// Server serves one gateway over HTTP.
type Server struct {
	gatewayID string
	gw        Gateway
	tokens    Tokens
	log       *slog.Logger
	mux       *http.ServeMux

	mu    sync.Mutex
	setup string // the setup token until it is used
}

// New returns a Server for deps.Gateway.
func New(cfg Config, deps Deps) (*Server, error) {
	if cfg.GatewayID == "" || deps.Gateway == nil || deps.Tokens == nil {
		return nil, errors.New("server: GatewayID, Gateway and Tokens are required")
	}
	s := &Server{
		gatewayID: cfg.GatewayID,
		gw:        deps.Gateway,
		tokens:    deps.Tokens,
		log:       cfg.Log,
		mux:       http.NewServeMux(),
		setup:     cfg.SetupToken,
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	s.mux.Handle("POST /auth/setup", s.fromThisSite(http.HandlerFunc(s.handleSetup)))
	s.mux.Handle("POST /auth/session", s.fromThisSite(http.HandlerFunc(s.handleSession)))
	s.mux.Handle("POST /rpc", s.fromThisSite(s.requireToken(http.HandlerFunc(s.handleRPC))))
	s.mux.Handle("GET /ws", s.fromThisSite(s.requireToken(http.HandlerFunc(s.handleWS))))
	if deps.Assets != nil {
		s.mux.Handle("GET /", withPageHeaders(http.FileServerFS(deps.Assets)))
	}
	return s, nil
}

// withPageHeaders adds headers that keep the UI's pages from loading
// anything from elsewhere or being framed by another site.
func withPageHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// Handler returns the server's HTTP handler, for tests and for callers that
// run their own http.Server.
func (s *Server) Handler() http.Handler { return s.mux }

// Serve answers connections on ln until ctx ends, then shuts down. It
// returns nil after a clean shutdown.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{
		Handler:           s.mux,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx }, // ends WebSocket connections with ctx
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return fmt.Errorf("server: %w", err)
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	err := srv.Shutdown(shutdownCtx)
	if serveErr := <-done; !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
	}
	if err != nil {
		return fmt.Errorf("server: shutdown: %w", err)
	}
	return nil
}

// writeJSON writes v as the response body with the given status.
func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		s.log.Debug("write response", "err", err)
	}
}

// writeError writes err as {"error": {...}} with the HTTP status for its code.
func (s *Server) writeError(w http.ResponseWriter, err error) {
	e := protocol.AsError(err)
	s.writeJSON(w, httpStatus(e.Code), struct {
		Error *protocol.Error `json:"error"`
	}{e})
}

func httpStatus(code protocol.Code) int {
	switch code {
	case protocol.CodeBadRequest:
		return http.StatusBadRequest
	case protocol.CodeUnauthorized:
		return http.StatusUnauthorized
	case protocol.CodeNotFound:
		return http.StatusNotFound
	case protocol.CodeConflict:
		return http.StatusConflict
	case protocol.CodeUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}
