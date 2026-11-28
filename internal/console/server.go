// Package console is the local web console (`gh assistant serve`): another
// front end over the same job files and config as the CLI, not a second
// engine. Reads come straight from the data directory; every action goes
// through the pipeline's own functions (gates, per-job locks, the guarded
// GitHub writer) and every config edit through config.Update.
//
// Security model: the server listens on loopback by default; a random token
// printed at start is exchanged for an HttpOnly, SameSite=Strict session
// cookie plus a per-session key that reaches only the page (in the URL
// fragment of the redirect, which is never sent to a server); every API call
// needs both, so the cookie alone, which browsers also send to other ports
// of the same host, is not enough. The Host header must name the server
// (DNS rebinding); state-changing requests must also be same-origin JSON. Third-party text is only
// ever returned as JSON and rendered as text by the page.
package console

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/bind"
	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/pipeline"
	"github.com/yintamaa/gh-assistant/internal/state"
)

//go:embed assets
var assets embed.FS

// Cookie and header names.
const (
	sessionCookie = "gha_session"
	keyHeader     = "X-GHA-Key"
	maxSessions   = 32
	maxBody       = 1 << 20
)

// Options configure a Server.
type Options struct {
	// Home is the data directory (jobs, logs, watch.json).
	Home string
	// ConfigPath is the config file edits are saved to.
	ConfigPath string
	// Token is the start token; empty generates one.
	Token string
	// Version is shown in the page footer.
	Version string
	// Engine builds a writing engine for an action (approve, resume,
	// abandon). It is called once per action.
	Engine func(ctx context.Context, cfg *config.Loaded) (*pipeline.Engine, error)
	// Bind drafts a profile for upstream without writing anything.
	Bind func(ctx context.Context, cfg *config.Loaded, upstream, id string) (*bind.Draft, error)
	// Catalogs returns a fresh catalog reader (detection and live model
	// lists); the server caches the one it uses until a refresh.
	Catalogs func() *agents.Catalogs
	// AllowedHosts are extra host names or addresses (without port) to
	// accept in the Host header besides the loopback names, for
	// --allow-remote. The port must still be the server's.
	AllowedHosts []string
	// Remote marks a console reachable from other machines: profile verify
	// commands (run as shell commands) are then read-only.
	Remote bool
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// UserHome is replaced by "~" in paths shown on the page; empty skips.
	UserHome string
}

type session struct {
	key     string
	created time.Time
}

// Server serves the console.
type Server struct {
	opt   Options
	token string
	port  string
	ctx   context.Context
	stop  context.CancelFunc

	mu       sync.Mutex
	sessions map[string]session

	runs   *runs
	drafts *drafts
	agents *agentsCache
	usage  usageCache
	static http.Handler
}

// New creates a server. Close cancels running actions.
func New(opt Options) (*Server, error) {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	token := opt.Token
	if token == "" {
		var err error
		if token, err = randomHex(24); err != nil {
			return nil, err
		}
	}
	sub, err := fs.Sub(assets, "assets")
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	s := &Server{opt: opt, token: token, ctx: ctx, stop: stop, sessions: map[string]session{},
		runs: newRuns(), drafts: newDrafts(), agents: &agentsCache{}, static: http.FileServer(http.FS(sub))}
	return s, nil
}

// Token is the start token to put in the URL.
func (s *Server) Token() string { return s.token }

// Listening records the address the server listens on, so the Host check
// knows its port.
func (s *Server) Listening(addr net.Addr) {
	if _, port, err := net.SplitHostPort(addr.String()); err == nil {
		s.port = port
	}
}

// Close cancels running actions and waits for them to stop.
func (s *Server) Close() {
	s.stop()
	s.runs.wait()
}

func (s *Server) store() state.Store { return state.Store{Dir: s.opt.Home} }

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func equal(a, b string) bool {
	return len(a) == len(b) && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// IsLoopback reports whether host (no port) is a loopback name or address.
func IsLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// hostAllowed checks the Host header against the names this server answers
// to, so a page on another origin that rebinds its DNS name to 127.0.0.1
// cannot talk to it.
func (s *Server) hostAllowed(hostport string) bool {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = hostport, "80" // browsers omit the default port
	}
	if s.port != "" && port != s.port {
		return false
	}
	if IsLoopback(host) {
		return true
	}
	for _, h := range s.opt.AllowedHosts {
		if strings.EqualFold(strings.Trim(h, "[]"), strings.Trim(host, "[]")) {
			return true
		}
	}
	return false
}

func securityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	securityHeaders(w)
	if !s.hostAllowed(r.Host) {
		http.Error(w, "host not allowed", http.StatusForbidden)
		return
	}
	switch {
	case strings.HasPrefix(r.URL.Path, "/api/"):
		s.serveAPI(w, r)
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	case r.URL.Path == "/":
		s.serveIndex(w, r)
	case r.URL.Path == "/favicon.ico":
		http.NotFound(w, r)
	case strings.HasPrefix(r.URL.Path, "/assets/") && path.Clean(r.URL.Path) == r.URL.Path:
		w.Header().Set("Cache-Control", "no-cache")
		r2 := r.Clone(r.Context())
		r2.URL.Path = strings.TrimPrefix(r.URL.Path, "/assets")
		s.static.ServeHTTP(w, r2)
	default:
		http.NotFound(w, r)
	}
}

// serveIndex exchanges ?token= for a session cookie (then redirects to drop
// the token from the address bar) and serves the page. The page itself holds
// no data; without a session its API calls fail and it says how to open it.
func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	if tok := r.URL.Query().Get("token"); tok != "" {
		if !equal(tok, s.token) {
			http.Error(w, "invalid token; open the URL printed by `gh assistant serve`", http.StatusUnauthorized)
			return
		}
		id, key, err := s.newSession()
		if err != nil {
			http.Error(w, "could not create a session", http.StatusInternalServerError)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: s.cookieName(), Value: id, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		w.Header().Set("Cache-Control", "no-store")
		// The key travels in the fragment: the browser keeps it for the page
		// and never sends it to any server, so it stays with this origin.
		w.Header().Set("Location", "/#key="+key)
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	data, err := assets.ReadFile("assets/index.html")
	if err != nil {
		http.Error(w, "missing page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (s *Server) newSession() (string, string, error) {
	id, err := randomHex(32)
	if err != nil {
		return "", "", err
	}
	key, err := randomHex(24)
	if err != nil {
		return "", "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sessions) >= maxSessions {
		// Drop the oldest session.
		var oldest string
		var at time.Time
		for k, v := range s.sessions {
			if oldest == "" || v.created.Before(at) {
				oldest, at = k, v.created
			}
		}
		delete(s.sessions, oldest)
	}
	s.sessions[id] = session{key: key, created: s.opt.Now()}
	return id, key, nil
}

// cookieName includes the port: cookies are scoped to the host, not the
// port, so two consoles on one machine would otherwise replace each other's
// session.
func (s *Server) cookieName() string {
	if s.port == "" {
		return sessionCookie
	}
	return sessionCookie + "_" + s.port
}

func (s *Server) session(r *http.Request) (session, bool) {
	c, err := r.Cookie(s.cookieName())
	if err != nil || c.Value == "" {
		return session{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sess := range s.sessions {
		if equal(id, c.Value) {
			return sess, true
		}
	}
	return session{}, false
}

// sameOrigin rejects requests a browser sent from another origin: the Origin
// header, when present, must be this server; otherwise Sec-Fetch-Site, when
// present, must say same-origin.
func sameOrigin(r *http.Request) bool {
	if o := r.Header.Get("Origin"); o != "" {
		return o == "http://"+r.Host
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin" || site == "none"
	}
	return true
}

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	sess, ok := s.session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, errors.New("no session: open the URL printed by `gh assistant serve`"))
		return
	}
	keyOK := equal(r.Header.Get(keyHeader), sess.key)
	switch r.Method {
	case http.MethodGet:
		if !keyOK {
			writeError(w, http.StatusUnauthorized, fmt.Errorf("missing or wrong %s header: open the URL printed by `gh assistant serve`", keyHeader))
			return
		}
	case http.MethodPost:
		if !sameOrigin(r) {
			writeError(w, http.StatusForbidden, errors.New("cross-origin request refused"))
			return
		}
		if !keyOK {
			writeError(w, http.StatusForbidden, fmt.Errorf("missing or wrong %s header", keyHeader))
			return
		}
		if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			writeError(w, http.StatusUnsupportedMediaType, errors.New("send application/json"))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	default:
		writeError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
		return
	}
	s.route(w, r, sess)
}
