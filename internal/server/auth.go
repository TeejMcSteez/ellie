package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"ellie/internal/protocol"
)

// CookieName is the cookie a browser keeps its token in.
const CookieName = "ellie_token"

// NewToken returns a new random token: 26 base32 characters, 130 bits.
func NewToken() string { return rand.Text() }

// HashToken returns the form a token is stored in. Tokens are random, so a
// plain SHA-256 is enough; there is nothing to guess.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// SetupParams is the body of POST /auth/setup.
type SetupParams struct {
	SetupToken string `json:"setupToken"`
}

// SetupResult answers POST /auth/setup. The token is also set as a cookie.
type SetupResult struct {
	Token string `json:"token"`
}

// handleSetup exchanges the one-time setup token for a long-lived token.
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	var p SetupParams
	if err := decodeBody(r, &p); err != nil {
		s.writeError(w, err)
		return
	}
	if !s.takeSetup(p.SetupToken) {
		s.writeError(w, protocol.Errorf(protocol.CodeUnauthorized, "that setup token is not valid; restart the gateway with -setup for a new one"))
		return
	}
	token := NewToken()
	if err := s.tokens.AddToken(r.Context(), HashToken(token)); err != nil {
		s.mu.Lock()
		s.setup = p.SetupToken // let the person try again
		s.mu.Unlock()
		s.log.Error("save token", "err", err)
		s.writeError(w, protocol.Errorf(protocol.CodeInternal, "could not save the new token; the gateway's log has the details"))
		return
	}
	s.log.Info("new sign-in token issued")
	setCookie(w, r, token)
	s.writeJSON(w, http.StatusOK, SetupResult{Token: token})
}

// SessionParams is the body of POST /auth/session.
type SessionParams struct {
	Token string `json:"token"`
}

// handleSession checks a long-lived token and sets it as the cookie, so a
// browser can sign in with a token the command line already has.
func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	var p SessionParams
	if err := decodeBody(r, &p); err != nil {
		s.writeError(w, err)
		return
	}
	ok, err := s.tokens.HasToken(r.Context(), HashToken(p.Token))
	if err != nil {
		s.log.Error("check token", "err", err)
		s.writeError(w, protocol.Errorf(protocol.CodeInternal, "could not check the token; the gateway's log has the details"))
		return
	}
	if !ok {
		s.writeError(w, protocol.Errorf(protocol.CodeUnauthorized, "that token is not valid"))
		return
	}
	setCookie(w, r, p.Token)
	s.writeJSON(w, http.StatusOK, struct{}{})
}

// setCookie keeps token in the browser where scripts cannot read it.
func setCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   400 * 24 * 60 * 60, // the longest browsers keep a cookie
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
	})
}

// takeSetup reports whether token is the setup token, and if so uses it up.
func (s *Server) takeSetup(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setup == "" || subtle.ConstantTimeCompare([]byte(s.setup), []byte(token)) != 1 {
		return false
	}
	s.setup = ""
	return true
}

// fromThisSite refuses a request that a page on another site makes from the
// browser, so the cookie can be used, and set, only by this gateway's pages.
func (s *Server) fromThisSite(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !sameOrigin(r) {
			s.writeError(w, protocol.Errorf(protocol.CodeUnauthorized, "requests from other sites are not accepted"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireToken lets a request through only with a known token, sent as
// "Authorization: Bearer <token>" or in the cookie.
func (s *Server) requireToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := bearer(r)
		if token == "" {
			if c, err := r.Cookie(CookieName); err == nil {
				token = c.Value
			}
		}
		if token == "" {
			s.writeError(w, protocol.Errorf(protocol.CodeUnauthorized, "sign in first: send a token as a bearer header"))
			return
		}
		ok, err := s.tokens.HasToken(r.Context(), HashToken(token))
		if err != nil {
			s.log.Error("check token", "err", err)
			s.writeError(w, protocol.Errorf(protocol.CodeInternal, "could not check the token; the gateway's log has the details"))
			return
		}
		if !ok {
			s.writeError(w, protocol.Errorf(protocol.CodeUnauthorized, "that token is not valid"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func bearer(r *http.Request) string {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return strings.TrimSpace(token)
}

// sameOrigin reports whether r has no Origin header (it did not come from a
// browser page) or one whose host is the host r was sent to.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

// maxBody bounds a request body. Messages are text, so this is generous.
const maxBody = 1 << 20

// decodeBody decodes a JSON request body into v, refusing unknown fields.
func decodeBody(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return protocol.Errorf(protocol.CodeBadRequest, "body: %v", err)
	}
	return nil
}
