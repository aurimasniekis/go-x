package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"sync"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

//go:embed web
var webFiles embed.FS

// domain is the RBAC domain of this app's users.
const domain = "app"

// Demo account created at start when it does not exist yet. A real service
// never ships a known password: it has a sign-up flow or an invitation.
const (
	demoUser     = "alice"
	demoPassword = "correct horse battery staple"
)

// Permissions the service's own routes check.
//
//nolint:gochecknoglobals // read-only permission and policy definitions
var (
	permNotesRead  = rbac.Permission{Object: "notes", Action: "read"}
	permNotesWrite = rbac.Permission{Object: "notes", Action: "write"}

	policy = rbac.Policy{
		Roles: map[rbac.Role][]rbac.Permission{"member": {permNotesRead, permNotesWrite}},
		Order: []rbac.Role{"member"},
	}
)

// Config is everything newApp needs from the outside.
type Config struct {
	// PublicURL is the origin the SPA is opened from.
	PublicURL string
	// Database is the SQLite file. Empty: everything lives in memory, which
	// is also what the tests of the "memory" mode use.
	Database string
	// Secret keys the recovery code, session and token digests. At least 32
	// bytes; the same value must be used on every start with the same database.
	Secret []byte
	// Hasher hashes passwords. Nil: Argon2id with the library defaults.
	Hasher *password.Hasher
	// Logger receives the API's internal errors. Nil: silent.
	Logger *slog.Logger
}

var errWeakSecret = errors.New("authspa: the secret must be at least 32 bytes")

// App is the wired service: the sign-in API, the service's own routes and
// the static SPA.
type App struct {
	API     *webapi.API
	handler http.Handler
	closeFn func() error
	notes   notes
}

// Handler is the whole HTTP application.
func (a *App) Handler() http.Handler { return a.handler }

// Close releases the database, if there is one.
func (a *App) Close() error { return a.closeFn() }

// backend is the part of the wiring that differs between the two modes:
// where users, sessions, tokens and throttle state live.
type backend struct {
	users    webapi.UserStore
	grants   rbac.GrantLoader
	sessions session.Store
	tokens   token.Store[webapi.TokenScope]
	backoff  ratelimit.BackoffStore
	// sessionOpts and tokenOpts configure the managers for this store, for
	// example the ID format auth/sqlstore expects.
	sessionOpts []session.Option
	tokenOpts   []token.Option
	// seed creates an account with the member role unless it exists.
	seed func(ctx context.Context, username, display, hash string) error
	// close releases what the backend opened.
	close func() error
}

// memoryBackend keeps everything in memory: a restart forgets it all.
// webapitest.MemoryStore is meant for tests; here it keeps the example short.
func memoryBackend() *backend {
	users := &webapitest.MemoryStore{}
	g := &memGrants{}
	return &backend{
		users: users, grants: g,
		sessions: session.NewMemoryStore(),
		tokens:   token.NewMemoryStore[webapi.TokenScope](),
		backoff:  ratelimit.NewMemoryStore(),
		seed: func(_ context.Context, username, display, hash string) error {
			users.Add(webapi.User{ID: "u-" + username, Username: username, DisplayName: display, PasswordHash: hash})
			g.add(rbac.Grant{Subject: "u-" + username, Role: "member", Domain: domain})
			return nil
		},
		close: func() error { return nil },
	}
}

// memGrants is an rbac.GrantLoader over a fixed, growing list.
type memGrants struct {
	mu sync.Mutex
	g  []rbac.Grant
}

func (m *memGrants) add(g rbac.Grant) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.g = append(m.g, g)
}

func (m *memGrants) LoadGrants(context.Context) ([]rbac.Grant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]rbac.Grant(nil), m.g...), nil
}

// sqliteBackend keeps users in the application's own tables and sessions,
// tokens and throttle state in the tables auth/sqlstore installs.
func sqliteBackend(ctx context.Context, path string) (*backend, error) {
	db, err := sqlitedb.Open(ctx, path, sqlitedb.WithLock())
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	users, err := newSQLUsers(ctx, db)
	if err == nil {
		err = sqlstore.Install(ctx, db)
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("install schema: %w", err)
	}
	return &backend{
		users: users, grants: users,
		sessions:    sqlstore.Sessions(db),
		tokens:      sqlstore.Tokens[webapi.TokenScope](db),
		backoff:     sqlstore.Backoff(db),
		sessionOpts: []session.Option{session.WithIDFunc(sqlstore.NewSessionID)},
		tokenOpts:   []token.Option{token.WithIDFunc(sqlstore.NewTokenID)},
		seed: func(ctx context.Context, username, display, hash string) error {
			if _, err := users.UserByUsername(ctx, username); err == nil {
				return nil
			} else if !errors.Is(err, webapi.ErrNotFound) {
				return err
			}
			_, err := users.create(ctx, username, display, hash, "member")
			return err
		},
		close: db.Close,
	}, nil
}

// newApp wires the modules together.
func newApp(ctx context.Context, cfg Config) (*App, error) {
	if len(cfg.Secret) < 32 {
		return nil, errWeakSecret
	}
	var (
		be  *backend
		err error
	)
	if cfg.Database == "" {
		be = memoryBackend()
	} else if be, err = sqliteBackend(ctx, cfg.Database); err != nil {
		return nil, err
	}
	a, err := wire(ctx, cfg, be)
	if err != nil {
		_ = be.close()
		return nil, err
	}
	return a, nil
}

func wire(ctx context.Context, cfg Config, be *backend) (*App, error) {
	hasher := cfg.Hasher
	if hasher == nil {
		var err error
		if hasher, err = password.New(); err != nil {
			return nil, fmt.Errorf("password hasher: %w", err)
		}
	}
	hash, err := hasher.Hash(ctx, demoPassword)
	if err != nil {
		return nil, fmt.Errorf("hash demo password: %w", err)
	}
	if err := be.seed(ctx, demoUser, "Alice Example", hash); err != nil {
		return nil, fmt.Errorf("seed demo user: %w", err)
	}

	// One master secret, one key per purpose: a leak of one digest table says
	// nothing about the others.
	sessHasher, err := session.NewHMAC("authspa-session", session.HMACKey{Version: 1, Secret: deriveKey(cfg.Secret, "session")})
	if err != nil {
		return nil, fmt.Errorf("session hasher: %w", err)
	}
	sessions, err := session.NewManager(be.sessions,
		append([]session.Option{session.WithNamespace("authspa"), session.WithHasher(sessHasher)}, be.sessionOpts...)...)
	if err != nil {
		return nil, fmt.Errorf("session manager: %w", err)
	}
	format := token.MustFormat("authspa", "at")
	tokHasher, err := token.NewHMAC(format.Prefix(), token.HMACKey{Version: 1, Secret: deriveKey(cfg.Secret, "api-token")})
	if err != nil {
		return nil, fmt.Errorf("token hasher: %w", err)
	}
	tokens, err := token.NewManager[webapi.TokenScope](format, be.tokens,
		append([]token.Option{token.WithHasher(tokHasher)}, be.tokenOpts...)...)
	if err != nil {
		return nil, fmt.Errorf("token manager: %w", err)
	}
	engine, err := rbac.New(ctx, policy, be.grants)
	if err != nil {
		return nil, fmt.Errorf("rbac: %w", err)
	}

	api, err := webapi.New(webapi.Config{
		PublicURL:   cfg.PublicURL,
		Users:       be.users,
		Sessions:    sessions,
		RBAC:        engine,
		Domain:      domain,
		RecoveryKey: deriveKey(cfg.Secret, "recovery-codes"),
		Hasher:      hasher,
		Tokens:      tokens,
	},
		webapi.WithIssuer("authspa"),
		webapi.WithLogger(cfg.Logger),
		// Failed sign-ins are throttled per account and per network. The
		// state is in the database when there is one, so it survives restarts.
		webapi.WithThrottle(ratelimit.NewBackoff(be.backoff)),
		// http://127.0.0.1:8080 and http://localhost:8080 are both fine
		// when trying it out. Never for a deployment.
		webapi.WithLoopbackAlias(true),
	)
	if err != nil {
		return nil, fmt.Errorf("webapi: %w", err)
	}

	app := &App{API: api, closeFn: be.close}
	site, err := fs.Sub(webFiles, "web")
	if err != nil {
		return nil, fmt.Errorf("static files: %w", err)
	}
	mux := http.NewServeMux()
	api.Mount(mux) // /auth/...: the sign-in API
	// The service's own routes use the same chain as the SPA's: session
	// cookie, same-origin check and the CSRF header on every unsafe request.
	mux.Handle("GET /api/notes", api.Browser()(api.RequirePermission(permNotesRead)(http.HandlerFunc(app.notes.list))))
	mux.Handle("POST /api/notes", api.Browser()(api.RequirePermission(permNotesWrite)(http.HandlerFunc(app.notes.add))))
	mux.Handle("/", http.FileServerFS(site))
	app.handler = secureHeaders(mux)
	return app, nil
}

// secureHeaders adds the headers a page that loads only its own files needs.
// There is no inline script or style, so the policy can stay strict.
func secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// deriveKey makes a purpose-specific key from the master secret.
func deriveKey(master []byte, label string) []byte {
	mac := hmac.New(sha256.New, master)
	mac.Write([]byte("authspa/" + label))
	return mac.Sum(nil)
}

// notes is the service's own resource: a list of strings per user, in memory.
type notes struct {
	mu   sync.Mutex
	byID map[string][]string
}

func (n *notes) list(w http.ResponseWriter, r *http.Request) {
	p, _ := webapi.PrincipalFrom(r.Context()) // the guards ran, so there is one
	n.mu.Lock()
	out := append([]string{}, n.byID[p.UserID]...)
	n.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"notes": out})
}

func (n *notes) add(w http.ResponseWriter, r *http.Request) {
	p, _ := webapi.PrincipalFrom(r.Context())
	var in struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in); err != nil || in.Text == "" || len(in.Text) > 200 {
		http.Error(w, "text is required and at most 200 bytes", http.StatusUnprocessableEntity)
		return
	}
	n.mu.Lock()
	if n.byID == nil {
		n.byID = map[string][]string{}
	}
	n.byID[p.UserID] = append(n.byID[p.UserID], in.Text)
	n.mu.Unlock()
	writeJSON(w, http.StatusCreated, map[string]any{"text": in.Text})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
