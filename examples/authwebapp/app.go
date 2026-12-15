package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/httpmw"
	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlmigrate"
)

var (
	errWeakSecret   = errors.New("secret_key must be at least 32 characters")
	errBadPublicURL = errors.New("public_url is not an http(s) origin")
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

//go:embed templates/*.html
var templateFiles embed.FS

// Permissions the app checks. Handlers ask "may this user do X?", never "is
// this user an admin?", so a role can change without touching handlers.
//
//nolint:gochecknoglobals // read-only permission and policy definitions, versioned with the program
var (
	permAccountRead   = rbac.Permission{Object: "account", Action: "read"}
	permAccountManage = rbac.Permission{Object: "account", Action: "manage"}
	permUsersRead     = rbac.Permission{Object: "users", Action: "read"}
	permUsersManage   = rbac.Permission{Object: "users", Action: "manage"}
)

// policy defines the roles in code, so they are versioned with the program.
// Who holds which role lives in the grants table.
//
//nolint:gochecknoglobals // read-only policy definition
var policy = rbac.Policy{
	Roles: map[rbac.Role][]rbac.Permission{
		roleMember: {permAccountRead, permAccountManage},
		roleAdmin:  {{Object: rbac.Wildcard, Action: rbac.Wildcard}},
	},
	Order: []rbac.Role{roleMember, roleAdmin},
}

// tokenScope is the scope of an API token: a subset of its owner's permissions.
type tokenScope struct {
	Perms []rbac.Permission `json:"perms"`
}

// tokenFormat makes tokens look like authapp_at_<43 characters>.
//
//nolint:gochecknoglobals // immutable value built once
var tokenFormat = token.MustFormat("authapp", "at")

// ssoProviderID names the single configured provider in flow state.
const ssoProviderID = "sso"

// Deps is everything newApp needs from the outside. Tests replace the audit
// sink and the OIDC client options (to trust a fake provider on loopback).
type Deps struct {
	DB          *sqlitedb.DB
	Settings    Settings
	Logger      *slog.Logger
	AuditSink   audit.Sink
	OIDCOptions []oidc.Option
	// Now is the clock for TOTP codes. Default: time.Now.
	Now func() time.Time
	// PasswordOptions tune Argon2id; tests use cheap parameters.
	PasswordOptions []password.Option
}

// App holds the wired modules. Handlers are methods on it.
type App struct {
	set    Settings
	log    *slog.Logger
	users  userStore
	tmpl   map[string]*template.Template
	secure bool // PublicURL is https: cookies get __Host- and Secure

	hasher    *password.Hasher
	totp      otp.TOTP
	now       func() time.Time
	recoveryK []byte

	sessions *session.Manager
	cookie   session.Cookie
	tokens   *token.Manager[tokenScope]
	rbac     *rbac.Engine
	audit    *audit.Recorder

	loginThrottle *ratelimit.Backoff // failed passwords and codes, persistent in a real app
	signupLimit   *ratelimit.Bucket  // sign-ups per client network
	proxies       []netip.Prefix

	oidc     *oidc.Client // nil when SSO is not configured
	provider oidc.Provider
}

// newApp migrates the database and wires the modules together.
func newApp(ctx context.Context, d Deps) (*App, error) {
	set := d.Settings
	if len(set.SecretKey.Value()) < 32 {
		return nil, errWeakSecret
	}
	pub, err := url.Parse(set.PublicURL)
	if err != nil || (pub.Scheme != "http" && pub.Scheme != "https") || pub.Host == "" {
		return nil, fmt.Errorf("%w: %q", errBadPublicURL, set.PublicURL)
	}
	log := d.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	if d.Now == nil {
		d.Now = time.Now
	}
	if err := migrate(ctx, d.DB, log); err != nil {
		return nil, err
	}

	a := &App{now: d.Now, set: set, log: log, users: userStore{d.DB}, secure: pub.Scheme == "https"}
	a.proxies, err = httpmw.ParsePrefixes(splitList(set.TrustedProxies)...)
	if err != nil {
		return nil, fmt.Errorf("trusted_proxies: %w", err)
	}
	if a.tmpl, err = loadTemplates(); err != nil {
		return nil, err
	}

	// auth/password: Argon2id with the library defaults.
	if a.hasher, err = password.New(d.PasswordOptions...); err != nil {
		return nil, err
	}

	// One master secret, one derived key per purpose, so a leak of one
	// digest table says nothing about the others.
	master := []byte(set.SecretKey.Value())
	a.recoveryK = deriveKey(master, "recovery-codes")

	// auth/session: server-side sessions in SQLite behind a Manager.
	sessHasher, err := session.NewHMAC("authapp-session", session.HMACKey{Version: 1, Secret: deriveKey(master, "session")})
	if err != nil {
		return nil, err
	}
	a.sessions, err = session.NewManager(sqlstore.Sessions(d.DB), session.WithNamespace("authapp"), session.WithHasher(sessHasher),
		session.WithIDFunc(sqlstore.NewSessionID))
	if err != nil {
		return nil, err
	}
	a.cookie = session.Cookie{Name: "authapp_session", Secure: a.secure}

	// auth/token: API tokens, digests keyed with their own derived key.
	tokHasher, err := token.NewHMAC(tokenFormat.Prefix(), token.HMACKey{Version: 1, Secret: deriveKey(master, "api-token")})
	if err != nil {
		return nil, err
	}
	a.tokens, err = token.NewManager[tokenScope](tokenFormat, sqlstore.Tokens[tokenScope](d.DB),
		token.WithHasher(tokHasher),
		token.WithIDFunc(sqlstore.NewTokenID),
		token.WithAudit(func(ctx context.Context, e token.Event) {
			log.DebugContext(ctx, "token event", "event", e.Type.String())
		}))
	if err != nil {
		return nil, err
	}

	// auth/rbac: roles from code, grants from the database.
	if a.rbac, err = a.newRBAC(ctx); err != nil {
		return nil, err
	}

	// audit: one recorder; the sink is a slog handler in main, memory in tests.
	sink := d.AuditSink
	if sink == nil {
		sink = audit.NewSlogSink(log)
	}
	a.audit = audit.New(sink, audit.WithLogger(log))

	// ratelimit: three free failures per account or network, then 1 s, 2 s,
	// 4 s ... up to 15 minutes. MemoryStore forgets on restart (see README).
	a.loginThrottle = ratelimit.NewBackoff(ratelimit.NewMemoryStore())
	a.signupLimit = ratelimit.NewBucket(0.1, 5) // 5 sign-ups at once, then one per 10 s per network

	// auth/oidc: optional "Sign in with SSO".
	if set.ssoEnabled() {
		a.provider = oidc.Provider{
			ID: ssoProviderID, Issuer: set.OIDC.Issuer, ClientID: set.OIDC.ClientID,
			ClientSecret: set.OIDC.ClientSecret.Value(), Scopes: []string{"openid", "profile", "email"},
		}
		opts := []oidc.Option{oidc.WithRedirectURI(strings.TrimSuffix(set.PublicURL, "/") + "/auth/sso/callback"), oidc.WithNamespace("authapp")}
		if set.OIDC.DevInsecureNetwork {
			log.Warn("oidc.dev_insecure_network is on: plain HTTP and private addresses are allowed for the provider")
			opts = append(opts, oidc.WithNetPolicy(netpolicy.Policy{AllowPrivate: true, AllowHTTP: func(string) bool { return true }}))
		}
		// OIDCOptions come last so tests can override the policy.
		a.oidc = oidc.NewClient(oidc.NewMemoryStore(), append(opts, d.OIDCOptions...)...)
	}
	return a, nil
}

// migrate applies migrations/*.sql in order, each in its own transaction (the
// application tables), then installs the session and token tables of
// auth/sqlstore.
func migrate(ctx context.Context, db *sqlitedb.DB, log *slog.Logger) error {
	dir, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		return fmt.Errorf("migrations: %w", err)
	}
	migs, err := sqlmigrate.Load(dir)
	if err != nil {
		return fmt.Errorf("load migrations: %w", err)
	}
	m, err := sqlmigrate.New(migs, sqlmigrate.WithLogger(log))
	if err != nil {
		return err
	}
	if _, err := m.Up(ctx, db.Write()); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if err := sqlstore.Install(ctx, db); err != nil {
		return fmt.Errorf("install auth stores: %w", err)
	}
	return nil
}

func (a *App) newRBAC(ctx context.Context) (*rbac.Engine, error) {
	return rbac.New(ctx, policy, a.users, rbac.WithLogger(a.log))
}

// deriveKey makes a purpose-specific key from the master secret.
func deriveKey(master []byte, label string) []byte {
	mac := hmac.New(sha256.New, master)
	mac.Write([]byte("authapp/" + label))
	return mac.Sum(nil)
}

func splitList(s string) []string {
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// can reports whether the user holds the permission in the app domain.
func (a *App) can(userID string, p rbac.Permission) bool {
	return a.rbac.Allowed(userID, domain, p)
}

// clientIP is the address httpmw resolved for the request.
func clientIP(r *http.Request) netip.Addr { return httpmw.ClientIPFrom(r.Context()) }

// record writes one audit event. The request's id and client address are put
// on the context here; u (nil when nobody is signed in) is the actor.
func (a *App) record(r *http.Request, u *User, e audit.Event) {
	ctx := audit.WithMeta(r.Context(), audit.Meta{
		RequestID: httpmw.RequestIDFrom(r.Context()), IP: clientIP(r), UserAgent: r.UserAgent(), Via: "http",
	})
	if u != nil {
		ctx = audit.WithActor(ctx, audit.Actor{Kind: audit.KindUser, ID: u.ID, Name: u.Username})
	}
	if err := a.audit.Record(ctx, e); err != nil {
		a.log.ErrorContext(ctx, "audit record failed", "action", e.Action, "err", err)
	}
}

// page is what every template receives.
type page struct {
	Title  string
	Nonce  string // CSP nonce for the inline style
	User   *User
	CSRF   string
	Error  string
	Notice string
	Next   string
	SSO    string // button label, empty when SSO is off
	Data   any
}

func loadTemplates() (map[string]*template.Template, error) {
	pages, err := fs.Glob(templateFiles, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("templates: %w", err)
	}
	out := map[string]*template.Template{}
	for _, p := range pages {
		name := strings.TrimSuffix(strings.TrimPrefix(p, "templates/"), ".html")
		if name == "layout" {
			continue
		}
		t, err := template.ParseFS(templateFiles, "templates/layout.html", p)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", p, err)
		}
		out[name] = t
	}
	return out, nil
}

// render writes a page. The session, when there is one, supplies the user
// and the CSRF token that every form on the page must send back.
func (a *App) render(w http.ResponseWriter, r *http.Request, status int, name string, p page) {
	p.Nonce = httpmw.Nonce(r.Context())
	if p.SSO == "" && a.oidc != nil {
		p.SSO = a.set.OIDC.Name
	}
	if s, ok := session.FromContext(r.Context()); ok && p.CSRF == "" {
		p.CSRF = a.sessions.CSRFToken(s)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := a.tmpl[name].ExecuteTemplate(w, "layout", p); err != nil {
		a.log.ErrorContext(r.Context(), "render", "page", name, "err", err)
	}
}

// fail renders a short error page.
func (a *App) fail(w http.ResponseWriter, r *http.Request, status int, msg string) {
	a.render(w, r, status, "message", page{Title: http.StatusText(status), Error: msg})
}

// Handler returns the whole application: browser pages behind the session
// middleware, the bearer-token API next to it, and the httpmw chain around both.
func (a *App) Handler() http.Handler {
	web := http.NewServeMux()
	a.routes(web)
	browser := a.sessions.Middleware(session.MiddlewareConfig{
		Cookie:        a.cookie,
		Origin:        a.set.PublicURL,
		LoopbackAlias: !a.secure, // let http://127.0.0.1:8080 work when PublicURL says localhost
		CSRFFormField: csrfField,
		OnError: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, session.ErrCrossOrigin) || errors.Is(err, session.ErrCSRF) {
				a.record(r, nil, audit.Event{Action: "request.blocked", Outcome: audit.OutcomeDenied, Reason: err.Error()})
				a.fail(w, r, http.StatusForbidden, "The request was blocked by the cross-site request check. Reload the page and try again.")
				return
			}
			a.log.ErrorContext(r.Context(), "session middleware", "err", err)
			a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		},
	})(web)

	root := http.NewServeMux()
	a.apiRoutes(root) // /api/...: bearer tokens, no cookies, no CSRF
	root.Handle("/", browser)

	return httpmw.Chain(
		httpmw.RequestID(httpmw.RequestIDConfig{}),
		httpmw.Resolver{Trusted: a.proxies}.Middleware,
		httpmw.SecurityHeaders(httpmw.SecurityConfig{HSTS: a.secure}),
		httpmw.NoStore(),
		httpmw.AccessLog(httpmw.AccessLogConfig{Logger: a.log}),
		httpmw.Recover(a.log, nil),
		httpmw.LimitBody(1<<20, nil),
	)(root)
}

// tokenTTL is how long API tokens made through the form live.
const tokenTTL = 30 * 24 * time.Hour
