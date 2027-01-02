---
title: Authentication with the auth modules
weight: 5
summary: "How password login, second factors, step-up, API tokens, OIDC and OAuth for MCP fit together, with the shared audit action catalogue."
---

The auth modules are small, storage-neutral building blocks. None of them
is a login system: each does one job, keeps its state in a store your
application implements, and leaves routing, pages and user records to you.
This guide shows the glue that turns them into a login system, one flow at
a time, and the audit action names they use (a convention of this guide).

| Module | Owns | Stays yours |
| ------ | ---- | ----------- |
| [auth/setup](../modules/auth/setup/_index.md) | the first administrator of a new installation, through a one-time token | the user table, the setup form and its routes |
| [auth/password](../modules/auth/password/_index.md) | Argon2id hashing, password policy, timing-equal dummy verify | the user table, the login form |
| [auth/otp](../modules/auth/otp/_index.md) | TOTP codes with replay guard, recovery codes | sealing and storing secrets, enrollment pages |
| [auth/session](../modules/auth/session/_index.md) | browser sessions, rotation, step-up checks, CSRF, origin checks, cookies | routes and who may reach them |
| [auth/token](../modules/auth/token/_index.md) | opaque bearer tokens: issue, authenticate, revoke | what a token's scope means |
| [auth/oidc](../modules/auth/oidc/_index.md) | the OpenID Connect relying-party protocol | linking identities to users |
| [auth/oauth](../modules/auth/oauth/_index.md) | OAuth 2.1 authorization server for MCP clients | login, the consent page, the MCP endpoint |
| [auth/oauthclient](../modules/auth/oauthclient/_index.md) | your users' connected accounts at external APIs: connect, refresh, reauthorize, disconnect (not sign-in) | the provider's settings, the connect button, the API calls |
| [wsserver](../modules/wsserver/sessions.md) | WebSockets that end with the session, admitted by single-use tickets | what travels over the socket, permission checks |
| [ratelimit](../modules/ratelimit/_index.md) | persistent login backoff, token buckets | which keys to throttle |
| [netpolicy](../modules/netpolicy/_index.md) | blocking requests to private networks | the policy exceptions |
| [keyring](../modules/keyring/_index.md) | versioned keys: sealing, keyed digests | where the master key lives |
| [audit](../modules/audit/_index.md) | the event model, recorder and sinks | which actions to record |

The snippets on this page were compiled against the v0.1.0 releases of
these modules, so the names and signatures matched them when the guide
was written; check them against the version you use. Each module's own guides cover its details and its threat model;
this page only shows how they connect.

## The pieces, wired once

Build everything once at start-up and share it across requests. The order
matters because later pieces use earlier ones: the keyring feeds keyed
digests to sessions, tokens and OAuth, and a sealer to OIDC; the audit
recorder is the hook every module reports to.

```go
// Scope is what an API token or an OAuth grant allows in this application.
type Scope struct{ Perms []string }

// User is the application's own account record. The auth modules never see
// it; they only get the facts you pass them.
type User struct {
    ID              string
    Name            string
    PasswordHash    string   // PHC string from password.Hasher
    TOTPSealed      []byte   // sealed TOTP secret; nil without a second factor
    TOTPLastStep    int64    // replay guard, 0 before the first use
    RecoveryDigests [][]byte // unused recovery codes, as keyed digests
}

// Users is the account storage the application implements over its
// database. Every method that changes state is a compare-and-swap, so that
// concurrent requests cannot both win.
type Users interface {
    ByName(ctx context.Context, name string) (User, bool, error)
    ByID(ctx context.Context, id string) (User, bool, error)
    ReplacePasswordHash(ctx context.Context, id, old, fresh string) (bool, error)
    AdvanceTOTPStep(ctx context.Context, id string, from, to int64) (bool, error)
    UseRecoveryCode(ctx context.Context, id string, digest []byte) (bool, error)
    // Federated identities are keyed by (issuer, subject), never by e-mail.
    Federated(ctx context.Context, issuer, subject string) (userID string, found bool, err error)
    LinkFederated(ctx context.Context, userID, issuer, subject string) error
    CreateFederated(ctx context.Context, c oidc.Claims) (userID string, err error)
}

// Deps is everything the application provides: stores and key material.
type Deps struct {
    Users        Users
    KeyStore     keyring.KeyStore
    SessionStore session.Store
    BackoffStore ratelimit.BackoffStore
    TokenStore   token.Store[Scope]
    OIDCStates   oidc.StateStore
    OAuthStore   oauth.Store[Scope]
    Sink         audit.Sink

    PublicURL   string // "https://app.example.com", no trailing slash
    KEK         []byte // key-encryption key, from a secret store
    RecoveryKey []byte // at least 32 random bytes, from a secret store
}

// App holds the shared pieces. All fields are safe for concurrent use.
type App struct {
    Users       Users
    Passwords   *password.Hasher
    Throttle    *ratelimit.Backoff // persistent: guessing credentials
    Flood       *ratelimit.Bucket  // in memory: hammering endpoints
    Sessions    *session.Manager
    Cookie      session.Cookie
    Origin      string
    TOTP        otp.TOTP
    Keys        *keyring.Keyring
    RecoveryKey []byte
    Tokens      *token.Manager[Scope]
    OIDC        *oidc.Client
    Providers   map[string]oidc.Provider
    JIT         oidc.JITRules // who may create an account by signing in
    OAuth       *oauth.Server[Scope]
    Audit       *audit.Recorder
}

// apiTokens is the format of personal API tokens: acme_pat_<43 characters>.
// OAuth access tokens use acme_at_..., so the prefix tells them apart.
var apiTokens = token.MustFormat("acme", "pat")

func NewApp(ctx context.Context, d Deps) (*App, error) {
    rec := audit.New(d.Sink)

    // One master key wraps per-purpose keys kept in the key store. Rotating
    // a purpose does not invalidate what it already protects.
    wrapper, err := keyring.NewLocalWrapper(d.KEK)
    if err != nil {
        return nil, err
    }
    keys, err := keyring.Load(ctx, d.KeyStore, wrapper,
        []keyring.Purpose{"field", "session", "token", "oidc"},
        keyring.WithAudit(func(ctx context.Context, e keyring.Event) {
            rec.Emit(ctx, audit.Event{
                Action:  e.Action, // the keyring's own names, "keyring.key.rotate"
                Actor:   audit.Actor{Kind: audit.KindSystem, ID: "keyring"},
                Target:  audit.Target{Kind: "key", ID: string(e.Purpose)},
                Details: map[string]any{"version": e.Version},
            })
        }))
    if err != nil {
        return nil, err
    }

    // Defaults: 30 minutes idle, 12 hours absolute, a 5-minute window in
    // which a login or second factor counts as recent.
    sessions, err := session.NewManager(d.SessionStore,
        session.WithNamespace("acme"),
        session.WithHasher(keys.Hasher("session")),
        session.WithAudit(sessionAudit(rec)))
    if err != nil {
        return nil, err
    }
    tokens, err := token.NewManager(apiTokens, d.TokenStore,
        token.WithHasher(keys.Hasher("token")),
        token.WithAudit(tokenAudit(rec)))
    if err != nil {
        return nil, err
    }
    oidcClient := oidc.NewClient(d.OIDCStates,
        oidc.WithRedirectURI(d.PublicURL+"/auth/oidc/callback"),
        oidc.WithSealer(keys.Sealer("oidc")))
    authServer, err := oauth.New[Scope](d.OAuthStore,
        oauth.WithIssuer(d.PublicURL),
        oauth.WithResource(d.PublicURL+"/mcp"),
        oauth.WithTokenPrefix("acme"),
        oauth.WithScopes([]oauth.ScopeInfo{{Name: "read", Description: "Read project data"}}),
        oauth.WithAuthorizationEndpoint(d.PublicURL+"/oauth/authorize"),
        oauth.WithClientIP(func(r *http.Request) string { return clientAddr(r) }),
        oauth.WithHasher(keys.Hasher("token")),
        oauth.WithAudit(oauthAudit(rec)))
    if err != nil {
        return nil, err
    }
    return &App{
        Users:       d.Users,
        Passwords:   &password.Hasher{}, // the zero value uses the defaults
        Throttle:    ratelimit.NewBackoff(d.BackoffStore),
        Flood:       ratelimit.NewBucket(5, 20), // per client: 5/s, bursts of 20
        Sessions:    sessions,
        Cookie:      session.Cookie{Name: "acme_session", Secure: true},
        Origin:      d.PublicURL,
        Keys:        keys,
        RecoveryKey: d.RecoveryKey,
        Tokens:      tokens,
        OIDC:        oidcClient,
        Providers:   map[string]oidc.Provider{},
        // The zero JITRules lets anyone with an account at a configured
        // provider create one here. State your rule: an allowed e-mail
        // domain (which also requires a verified address), or at least a
        // verified address.
        JIT: oidc.JITRules{EmailDomains: []string{"example.com"}},
        OAuth:       authServer,
        Audit:       rec,
    }, nil
}

// clientAddr is the address of the client. Behind a reverse proxy, return
// the address your trusted proxy setup established, never a header the
// client can set.
func clientAddr(r *http.Request) string { return r.RemoteAddr }
```

Things to notice:

- The zero `password.Hasher` is ready: Argon2id with 64 MiB, 3 passes and 2
  lanes, a 12-character minimum, a 1024-byte maximum and at most two
  hashes at a time. [Parameters](../modules/auth/password/parameters.md)
  explains the OWASP-minimum preset for small hosts.
- Sessions, tokens and OAuth store only digests of what they hand out. A
  keyring hasher makes those digests keyed, so a copy of the tables does
  not let anyone check a stolen token. Without it they fall back to plain
  SHA-256, which is acceptable for 256-bit random values but gives up the
  key-rotation story.
- `ratelimit.Backoff` keeps its state in your database, because guessing
  must not reset with a restart. `Bucket` lives in memory, because
  flooding protection only needs to survive the minute.
- Functions that appear below as `sessionAudit`, `tokenAudit` and
  `oauthAudit` are in [the audit section](#the-shared-audit-catalogue).

## Password login

A login has four jobs: refuse early when the client is guessing, verify
the password in constant time even when the account does not exist, upgrade
old hashes, and issue a session that is only as powerful as what was
proved. The first three are one helper that both the login and the
re-authentication page use:

```go
var errBadLogin = errors.New("invalid user name or password")

// throttledError is returned while a key is blocked.
type throttledError struct{ RetryAfter time.Duration }

func (e *throttledError) Error() string { return "too many attempts" }

// checkPassword runs one throttled password check. Every refusal that the
// client may see is errBadLogin or *throttledError; anything else is a
// store failure that should become a 5xx.
func (a *App) checkPassword(ctx context.Context, remoteAddr, name, pw string) (User, error) {
    // The account key uses the typed name, known or not, so the answer does
    // not reveal which accounts exist. The network key stops one client
    // from spraying many accounts.
    account := "acct:" + strings.ToLower(strings.TrimSpace(name))
    attempt, err := a.Throttle.Attempt(ctx, account, "ip:"+ratelimit.IPKey(remoteAddr))
    if err != nil {
        return User{}, err // fail closed: no attempt, no check
    }
    if !attempt.Allowed {
        return User{}, &throttledError{RetryAfter: attempt.RetryAfter}
    }
    // Resolve the attempt even if the client goes away mid-request.
    rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
    defer cancel()

    u, found, err := a.Users.ByName(ctx, name)
    if err != nil {
        _ = attempt.Succeed(rctx) // our failure, not a guess: withdraw, reset nothing
        return User{}, err
    }
    ok := false
    if !found {
        a.Passwords.VerifyDummy(ctx, pw) // the same work as a wrong password
    } else {
        var needsRehash bool
        ok, needsRehash, err = a.Passwords.Verify(ctx, u.PasswordHash, pw)
        if err != nil {
            ok = false // corrupt or unsupported hash: a failed login; log it
        }
        if ok && needsRehash {
            // The stored hash uses older parameters: replace it, but only if
            // nobody changed the password in the meantime.
            if fresh, err := a.Passwords.Hash(ctx, pw); err == nil {
                _, _ = a.Users.ReplacePasswordHash(ctx, u.ID, u.PasswordHash, fresh)
            }
        }
    }
    if !ok {
        if err := attempt.Fail(rctx); err != nil {
            return User{}, err
        }
        return User{}, errBadLogin
    }
    // Reset the account key only. Resetting the network key would let an
    // attacker clear their failures by logging in to an account of their own.
    if err := attempt.Succeed(rctx, account); err != nil {
        return User{}, err
    }
    return u, nil
}
```

The login handler turns the result into a session. A user with a second
factor gets a **limited** session: a real session with a cookie and a CSRF
token that the rest of the application must treat as "signed in, not yet
trusted".

```go
func (a *App) Login(w http.ResponseWriter, r *http.Request) {
    ctx := r.Context()
    name, pw := r.PostFormValue("username"), r.PostFormValue("password")

    u, err := a.checkPassword(ctx, clientAddr(r), name, pw)
    var throttled *throttledError
    switch {
    case errors.As(err, &throttled):
        a.audit(ctx, ActionUserLogin, audit.OutcomeDenied, "throttled", audit.Actor{Name: name}, audit.Target{})
        w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(throttled.RetryAfter.Seconds()))))
        http.Error(w, "too many attempts", http.StatusTooManyRequests)
        return
    case errors.Is(err, errBadLogin):
        a.audit(ctx, ActionUserLogin, audit.OutcomeFailure, "invalid_credentials", audit.Actor{Name: name}, audit.Target{})
        http.Error(w, errBadLogin.Error(), http.StatusUnauthorized)
        return
    case err != nil:
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }

    // A browser that still holds an old session must not keep it.
    if old, ok := a.Cookie.Value(r); ok {
        _ = a.Sessions.Revoke(ctx, old, "replaced by login")
    }
    tok, s, err := a.Sessions.Create(ctx, session.CreateInput{
        UserID:    u.ID,
        Method:    "password",
        Limited:   u.TOTPSealed != nil, // wait for the second factor
        IP:        clientAddr(r),
        UserAgent: r.UserAgent(),
    })
    if err != nil {
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    http.SetCookie(w, a.Cookie.New(tok)) // a browser-session cookie, __Host- prefixed
    a.audit(ctx, ActionUserLogin, audit.OutcomeSuccess, "", audit.Actor{Kind: audit.KindUser, ID: u.ID}, audit.Target{Kind: "session", ID: s.ID})
    if s.Limited {
        http.Redirect(w, r, "/login/mfa", http.StatusSeeOther)
        return
    }
    http.Redirect(w, r, safeNext(r.PostFormValue("next")), http.StatusSeeOther)
}
```

The audit helper used here and below fills the actor and target; the
recorder adds the time, ID and request metadata (see
[the audit section](#the-shared-audit-catalogue)).

Rules the handler follows, each of which the modules make easy to keep:

- The response never says which of user name or password was wrong, and
  unknown accounts cost as much time as known ones.
- Throttling is checked before the password is, and a refused attempt
  records nothing, so a blocked client learns nothing about its guesses.
- A new session is created at every login, never reused, so a session ID
  planted before login is worthless after it.
- The session cookie is a browser-session cookie by default, `HttpOnly`,
  `SameSite=Lax` and, when `Secure`, `__Host-` prefixed.

See [Login](../modules/auth/password/login.md) and
[Throttling logins](../modules/ratelimit/login-throttling.md).

### The second factor

The limited session now waits for a code. The second-factor check is its
own helper because step-up reuses it. It is throttled under its own keys
(a wrong code is a guess too), accepts a TOTP code or a recovery code, and
makes both single-use:

```go
var errBadCode = errors.New("invalid code")

func (a *App) checkSecondFactor(ctx context.Context, remoteAddr, userID, code string) (method string, err error) {
    account := "mfa:" + userID
    attempt, err := a.Throttle.Attempt(ctx, account, "ip:"+ratelimit.IPKey(remoteAddr))
    if err != nil {
        return "", err
    }
    if !attempt.Allowed {
        return "", &throttledError{RetryAfter: attempt.RetryAfter}
    }
    rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
    defer cancel()

    u, found, err := a.Users.ByID(ctx, userID)
    if err != nil {
        _ = attempt.Succeed(rctx) // our failure, not a guess
        return "", err            // a store failure: the caller answers 5xx
    }
    if !found || u.TOTPSealed == nil {
        if err := attempt.Fail(rctx); err != nil {
            return "", err
        }
        return "", errBadCode
    }

    // The secret is sealed with the user's ID as additional data, so a
    // sealed value copied to another row does not open.
    secret, err := a.Keys.Open("field", keyring.AAD("users", "totp_secret", u.ID), u.TOTPSealed)
    if err != nil {
        _ = attempt.Succeed(rctx)
        return "", err
    }
    if step, ok := a.TOTP.Verify(secret, code, time.Now(), u.TOTPLastStep); ok {
        // Compare-and-swap: if two requests carry the same code, one loses.
        if won, err := a.Users.AdvanceTOTPStep(ctx, u.ID, u.TOTPLastStep, step); err == nil && won {
            return "totp", attempt.Succeed(rctx, account)
        }
    }
    digest := otp.RecoveryHMAC(a.RecoveryKey, u.ID)
    if i, ok := otp.MatchRecovery(digest, code, u.RecoveryDigests); ok {
        if used, err := a.Users.UseRecoveryCode(ctx, u.ID, u.RecoveryDigests[i]); err == nil && used {
            return "recovery", attempt.Succeed(rctx, account)
        }
    }
    if err := attempt.Fail(rctx); err != nil {
        return "", err
    }
    return "", errBadCode
}

// VerifyMFA completes sign-in: the limited session is replaced by a full
// one that records the second factor.
func (a *App) VerifyMFA(w http.ResponseWriter, r *http.Request) {
    ctx := r.Context()
    s, ok := session.FromContext(ctx)
    tok, hasCookie := a.Cookie.Value(r)
    if !ok || !hasCookie || !s.Limited {
        http.Error(w, "forbidden", http.StatusForbidden)
        return
    }
    method, err := a.checkSecondFactor(ctx, clientAddr(r), s.UserID, r.PostFormValue("code"))
    var throttled *throttledError
    switch {
    case errors.As(err, &throttled):
        w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(throttled.RetryAfter.Seconds()))))
        http.Error(w, "too many attempts", http.StatusTooManyRequests)
        return
    case errors.Is(err, errBadCode):
        a.audit(ctx, ActionMFAVerify, audit.OutcomeFailure, "invalid_code", audit.Actor{Kind: audit.KindUser, ID: s.UserID}, audit.Target{Kind: "session", ID: s.ID})
        http.Error(w, errBadCode.Error(), http.StatusUnauthorized)
        return
    case err != nil:
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    // Rotate on every privilege change: the old token dies, the new one
    // has MFAAt set and Limited cleared.
    newTok, s, err := a.Sessions.Rotate(ctx, tok, session.RotateInput{MFA: true})
    if err != nil {
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    http.SetCookie(w, a.Cookie.New(newTok))
    a.audit(ctx, ActionMFAVerify, audit.OutcomeSuccess, "", audit.Actor{Kind: audit.KindUser, ID: s.UserID}, audit.Target{Kind: "session", ID: s.ID})
    if method == "recovery" {
        a.audit(ctx, ActionRecoveryCodeUse, audit.OutcomeSuccess, "", audit.Actor{Kind: audit.KindUser, ID: s.UserID}, audit.Target{Kind: "user", ID: s.UserID})
    }
    http.Redirect(w, r, "/", http.StatusSeeOther)
}
```

Enrollment is the other half: [TOTP enrollment](../modules/auth/otp/totp.md)
shows how to generate and seal the secret, and
[Recovery codes](../modules/auth/otp/recovery-codes.md) how to issue and
store them. Both guides assume the sealing shown here.

### Mounting the routes

The session middleware loads the session, refuses unsafe requests that are
not provably same-origin, and checks the CSRF token. A limited session may
reach only the second-factor and sign-out routes, which is why
`requireSession` refuses limited sessions and the two routes that accept
them are named separately:

```go
// requireSession admits full sessions only. A signed-out visitor is sent
// to the login page, a limited session (password proved, second factor
// not yet) to the second-factor page. Guard every route with it unless the
// route is one of the few that must accept a limited session.
func requireSession(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        s, ok := session.FromContext(r.Context())
        switch {
        case !ok:
            http.Redirect(w, r, "/login", http.StatusSeeOther)
        case s.Limited:
            http.Redirect(w, r, "/login/mfa", http.StatusSeeOther)
        default:
            next.ServeHTTP(w, r.WithContext(withActor(r.Context(), s)))
        }
    })
}

// requireAnySession also admits a limited session. Use it only for the
// second-factor page and for signing out, never for anything that shows
// or changes data.
func requireAnySession(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        s, ok := session.FromContext(r.Context())
        if !ok {
            http.Redirect(w, r, "/login", http.StatusSeeOther)
            return
        }
        next.ServeHTTP(w, r.WithContext(withActor(r.Context(), s)))
    })
}

// withActor records the acting user for every audit event of the request.
func withActor(ctx context.Context, s session.Session) context.Context {
    return audit.WithActor(ctx, audit.Actor{Kind: audit.KindUser, ID: s.UserID})
}

// Logout ends the session and clears the cookie. A limited session may
// sign out too.
func (a *App) Logout(w http.ResponseWriter, r *http.Request) {
    if tok, ok := a.Cookie.Value(r); ok {
        if err := a.Sessions.Revoke(r.Context(), tok, ""); err != nil {
            http.Error(w, "unavailable", http.StatusServiceUnavailable)
            return
        }
    }
    http.SetCookie(w, a.Cookie.Clear())
    http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (a *App) Routes() http.Handler {
    browser := http.NewServeMux()
    browser.HandleFunc("POST /login", a.Login)
    // The only routes a limited session may reach:
    browser.Handle("POST /login/mfa", requireAnySession(http.HandlerFunc(a.VerifyMFA)))
    browser.Handle("POST /logout", requireAnySession(http.HandlerFunc(a.Logout)))
    // Step-up pages, see the next section. Both need a full session.
    browser.Handle("POST /reauth", requireSession(http.HandlerFunc(a.Reauth)))
    browser.Handle("POST /reauth/mfa", requireSession(http.HandlerFunc(a.ReauthMFA)))
    browser.Handle("GET /auth/oidc/{provider}/reauth", requireSession(http.HandlerFunc(a.OIDCReauth)))
    browser.Handle("GET /auth/oidc/{provider}/link", requireSession(a.RequireRecent(false, http.HandlerFunc(a.OIDCLink))))
    // Everything else is a full-session route:
    browser.Handle("GET /settings", requireSession(http.HandlerFunc(a.settings)))
    // ... the other routes of the application, each behind requireSession

    mux := http.NewServeMux()
    // Browser routes: sessions, same-origin checks and CSRF.
    mux.Handle("/", a.Sessions.Middleware(session.MiddlewareConfig{
        Cookie: a.Cookie,
        Origin: a.Origin,
    })(browser))
    // Bearer-token routes: no cookie, no Origin header, so they bypass the
    // session middleware and authenticate in their own handler.
    mux.Handle("/api/", a.APIAuth(http.HandlerFunc(a.api)))
    mux.Handle("/mcp", http.HandlerFunc(a.mcp))
    return mux
}

func (a *App) settings(w http.ResponseWriter, r *http.Request) {
    s, _ := session.FromContext(r.Context())
    // Put the CSRF token in the page; scripts send it back in the
    // X-CSRF-Token header. It is derived from the session's own secret.
    fmt.Fprintf(w, "csrf=%s", a.Sessions.CSRFToken(s))
}
```

Bearer clients send no cookies and no `Origin` header, so keep them out of
the session middleware. The two kinds of caller never share a handler, and
a request with a session cookie never gets bearer treatment or the other
way round.

## Step-up for sensitive actions

Changing the password or e-mail address, managing second factors, creating
API tokens and approving OAuth clients should need proof that the person
at the keyboard is the account owner **now**, not that someone signed in
twelve hours ago. The session records when each proof happened; the
manager's `RequireRecent` compares it with the re-authentication window
(5 minutes by default).

```go
// RequireRecent guards a handler. needMFA also demands a recent second
// factor. It sends the user to the page that gets them the missing proof.
func (a *App) RequireRecent(needMFA bool, next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        s, ok := session.FromContext(r.Context())
        if !ok {
            http.Redirect(w, r, "/login", http.StatusSeeOther)
            return
        }
        back := url.QueryEscape(r.URL.RequestURI())
        if s.Limited { // password-only proof never counts, and re-entering it cannot help
            http.Redirect(w, r, "/login/mfa", http.StatusSeeOther)
            return
        }
        switch err := a.Sessions.RequireRecent(s, needMFA); {
        case err == nil:
            next.ServeHTTP(w, r)
        case errors.Is(err, session.ErrMFARequired):
            http.Redirect(w, r, "/reauth/mfa?next="+back, http.StatusSeeOther)
        default: // session.ErrReauthRequired
            http.Redirect(w, r, "/reauth?next="+back, http.StatusSeeOther)
        }
    })
}

// Reauth takes the password again. The session is rotated with
// Reauthenticated set, which restarts the absolute lifetime and AuthAt.
func (a *App) Reauth(w http.ResponseWriter, r *http.Request) {
    ctx := r.Context()
    s, ok := session.FromContext(ctx)
    tok, hasCookie := a.Cookie.Value(r)
    if !ok || !hasCookie || s.Limited {
        http.Error(w, "forbidden", http.StatusForbidden)
        return
    }
    u, found, err := a.Users.ByID(ctx, s.UserID)
    if err != nil || !found {
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    // The same throttled check as login, for the signed-in user.
    _, err = a.checkPassword(ctx, clientAddr(r), u.Name, r.PostFormValue("password"))
    var throttled *throttledError
    switch {
    case errors.As(err, &throttled):
        w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(throttled.RetryAfter.Seconds()))))
        http.Error(w, "too many attempts", http.StatusTooManyRequests)
        return
    case errors.Is(err, errBadLogin):
        a.audit(ctx, ActionUserReauth, audit.OutcomeFailure, "invalid_credentials", audit.Actor{Kind: audit.KindUser, ID: u.ID}, audit.Target{Kind: "session", ID: s.ID})
        http.Error(w, "re-authentication failed", http.StatusUnauthorized)
        return
    case err != nil:
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    newTok, s, err := a.Sessions.Rotate(ctx, tok, session.RotateInput{Reauthenticated: true})
    if err != nil {
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    http.SetCookie(w, a.Cookie.New(newTok))
    a.audit(ctx, ActionUserReauth, audit.OutcomeSuccess, "", audit.Actor{Kind: audit.KindUser, ID: u.ID}, audit.Target{Kind: "session", ID: s.ID})
    http.Redirect(w, r, safeNext(r.FormValue("next")), http.StatusSeeOther)
}

// ReauthMFA asks for a fresh second factor (a TOTP or recovery code).
func (a *App) ReauthMFA(w http.ResponseWriter, r *http.Request) {
    ctx := r.Context()
    s, ok := session.FromContext(ctx)
    tok, hasCookie := a.Cookie.Value(r)
    if !ok || !hasCookie || s.Limited {
        http.Error(w, "forbidden", http.StatusForbidden)
        return
    }
    _, err := a.checkSecondFactor(ctx, clientAddr(r), s.UserID, r.PostFormValue("code"))
    var throttled *throttledError
    switch {
    case errors.As(err, &throttled):
        w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(throttled.RetryAfter.Seconds()))))
        http.Error(w, "too many attempts", http.StatusTooManyRequests)
        return
    case errors.Is(err, errBadCode):
        a.audit(ctx, ActionMFAVerify, audit.OutcomeFailure, "invalid_code", audit.Actor{Kind: audit.KindUser, ID: s.UserID}, audit.Target{Kind: "session", ID: s.ID})
        http.Error(w, "invalid code", http.StatusUnauthorized)
        return
    case err != nil:
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    newTok, s, err := a.Sessions.Rotate(ctx, tok, session.RotateInput{MFA: true})
    if err != nil {
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    http.SetCookie(w, a.Cookie.New(newTok))
    a.audit(ctx, ActionMFAVerify, audit.OutcomeSuccess, "", audit.Actor{Kind: audit.KindUser, ID: s.UserID}, audit.Target{Kind: "session", ID: s.ID})
    http.Redirect(w, r, safeNext(r.FormValue("next")), http.StatusSeeOther)
}
```

Then guard what matters:

```go
func (a *App) sensitiveRoutes(mux *http.ServeMux) {
    // Password-only proof is enough to see the list of tokens...
    mux.Handle("GET /settings/tokens", a.RequireRecent(false, http.HandlerFunc(a.tokenList)))
    // ... creating one also needs the second factor.
    mux.Handle("POST /settings/tokens", a.RequireRecent(true, http.HandlerFunc(a.tokenCreate)))
}
```

`safeNext` keeps a redirect target on this site. `session.SafeRedirect` returns `"/"` for anything that is not a local path: an absolute URL, a protocol-relative `//host`, or a page you name, such as `/login`. Never redirect to a value taken from the request without it. Define it once:

```go
func safeNext(next string) string {
    target, _ := session.SafeRedirect(next, "/login", "/logout")
    return target
}
```

[Second factors and step-up](../modules/auth/session/step-up.md) covers
the model in more depth.

## API tokens

Personal API tokens are opaque strings, `acme_pat_` and 43 random
characters. The store keeps a digest and the last few characters as a
hint; the full token is shown once, when it is created. Issue them behind
step-up, because a token outlives the session that created it:

```go
func (a *App) tokenCreate(w http.ResponseWriter, r *http.Request) {
    ctx := r.Context()
    s, _ := session.FromContext(ctx)
    raw, rec, err := a.Tokens.Issue(ctx, token.IssueInput[Scope]{
        Name:    r.PostFormValue("name"),
        OwnerID: s.UserID,
        Scope:   Scope{Perms: []string{"read"}},
        TTL:     90 * 24 * time.Hour,
    })
    if err != nil {
        http.Error(w, "could not create the token", http.StatusBadRequest)
        return
    }
    // Show raw once; afterwards only rec.Hint ("…last characters") is known.
    fmt.Fprintf(w, "token %s (%s): %s", rec.Name, rec.Hint, raw)
}

func (a *App) tokenList(w http.ResponseWriter, r *http.Request) {
    s, _ := session.FromContext(r.Context())
    recs, err := a.Tokens.List(r.Context(), token.Filter{OwnerID: s.UserID})
    if err != nil {
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    for _, rec := range recs {
        fmt.Fprintf(w, "%s %s %s\n", rec.ID, rec.Name, rec.Hint)
    }
}
```

Authenticating a request is one call. Every refusal is the same
`token.ErrInvalid` (the reason goes to the audit hook), and a store error
is not a refusal, so it must not sign anyone out:

```go
type principalKey struct{}

// APIAuth authenticates "Authorization: Bearer acme_pat_..." requests.
func (a *App) APIAuth(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        ctx := r.Context()
        // Cheap flood protection before any lookup. Wrong tokens are not
        // guessable (256 bits), so no persistent backoff is needed here.
        if ok, wait := a.Flood.Allow("ip:" + ratelimit.IPKey(clientAddr(r))); !ok {
            w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
            http.Error(w, "too many requests", http.StatusTooManyRequests)
            return
        }
        raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
        if !ok {
            w.Header().Set("WWW-Authenticate", "Bearer")
            http.Error(w, "unauthorized", http.StatusUnauthorized)
            return
        }
        addr, _ := netip.ParseAddrPort(clientAddr(r)) // a zero Addr skips CIDR checks only for tokens without CIDRs
        rec, err := a.Tokens.Authenticate(ctx, raw, addr.Addr())
        switch {
        case errors.Is(err, token.ErrInvalid):
            w.Header().Set("WWW-Authenticate", "Bearer")
            http.Error(w, "unauthorized", http.StatusUnauthorized)
            return
        case err != nil:
            http.Error(w, "unavailable", http.StatusServiceUnavailable)
            return
        }
        ctx = audit.WithActor(ctx, audit.Actor{Kind: audit.KindToken, ID: rec.ID, Name: rec.Name})
        ctx = context.WithValue(ctx, principalKey{}, rec)
        next.ServeHTTP(w, r.WithContext(ctx))
    })
}

func (a *App) api(w http.ResponseWriter, r *http.Request) {
    rec := r.Context().Value(principalKey{}).(token.Record[Scope])
    fmt.Fprintf(w, "hello %s with %v", rec.OwnerID, rec.Scope.Perms)
}
```

The token's scope is yours to interpret: check it in the handler. See
[Issuing tokens](../modules/auth/token/issuing.md) for parent and child
tokens, source CIDRs and expiry, and
[Key rotation and hashing](../modules/auth/token/hashing.md).

## OpenID Connect: login, link and step-up

`auth/oidc` is the protocol: it builds the authorization request with
PKCE, keeps a single-use state, checks the browser binding cookie,
exchanges the code, verifies the ID token and returns claims. Everything
about users is yours. One flow function serves three purposes, which come
back unchanged in the result:

| Purpose | Who starts it | Result handling |
| ------- | ------------- | --------------- |
| `login` | an anonymous visitor | find the user by (issuer, subject); maybe create one; create a session |
| `link` | a signed-in user who recently authenticated | attach the identity to that user; rotate the session |
| `reauth` | a signed-in user for step-up | verify the provider authenticated them again; rotate with `Reauthenticated` |

Network policy is hardened by default: https only, public addresses only,
endpoints on the issuer's own registrable domain, RS256, ES256 and EdDSA
only. Relax it per provider only for an identity provider on an internal
network, with the narrowest exception:

```go
// internalIdP builds a client that may reach one internal identity
// provider and nothing else on the private network.
func internalIdP(states oidc.StateStore, redirect string) *oidc.Client {
    return oidc.NewClient(states,
        oidc.WithRedirectURI(redirect),
        oidc.WithNetPolicy(netpolicy.Policy{
            AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("192.0.2.20/32")},
        }))
}
```

Starting a flow sets the binding cookie and redirects:

```go
func (a *App) oidcStart(w http.ResponseWriter, r *http.Request, in oidc.StartInput) {
    p, ok := a.Providers[r.PathValue("provider")]
    if !ok {
        http.NotFound(w, r)
        return
    }
    start, err := a.OIDC.Start(r.Context(), p, in)
    if err != nil {
        http.Error(w, "sign-in is unavailable", http.StatusBadGateway)
        return
    }
    http.SetCookie(w, &http.Cookie{
        Name:     "__Host-acme_oidc",
        Value:    start.Binding,
        Path:     "/",
        Expires:  start.ExpiresAt,
        Secure:   true,
        HttpOnly: true,
        SameSite: http.SameSiteLaxMode, // the callback is a top-level redirect
    })
    http.Redirect(w, r, start.RedirectURL, http.StatusFound)
}

// OIDCLogin starts a sign-in. Rate limit it: it needs no authentication
// and every call stores a flow.
func (a *App) OIDCLogin(w http.ResponseWriter, r *http.Request) {
    if ok, _ := a.Flood.Allow("oidc:" + ratelimit.IPKey(clientAddr(r))); !ok {
        http.Error(w, "too many requests", http.StatusTooManyRequests)
        return
    }
    a.oidcStart(w, r, oidc.StartInput{Purpose: "login", ReturnTo: r.FormValue("next")})
}

// OIDCLink starts linking an identity to the signed-in user. The flow is
// bound to this user and session, so a link started in one browser cannot
// be finished in another.
func (a *App) OIDCLink(w http.ResponseWriter, r *http.Request) {
    s, _ := session.FromContext(r.Context())
    a.oidcStart(w, r, oidc.StartInput{Purpose: "link", UserID: s.UserID, SessionID: s.ID, ReturnTo: "/settings"})
}

// OIDCReauth asks the provider to authenticate the user again
// (prompt=login) and requires a fresh authentication time in the answer.
func (a *App) OIDCReauth(w http.ResponseWriter, r *http.Request) {
    s, _ := session.FromContext(r.Context())
    a.oidcStart(w, r, oidc.StartInput{Purpose: "reauth", UserID: s.UserID, SessionID: s.ID, Reauth: true, ReturnTo: r.FormValue("next")})
}
```

One callback finishes all three. The result's `UserID` and `SessionID` are
what `Start` was given: compare them with the **current** session, or an
attacker could finish their own flow in your browser.

```go
func (a *App) OIDCCallback(w http.ResponseWriter, r *http.Request) {
    ctx := r.Context()
    p, ok := a.Providers[r.PathValue("provider")]
    if !ok {
        http.NotFound(w, r)
        return
    }
    binding, _ := r.Cookie("__Host-acme_oidc")
    in := oidc.CallbackInput{
        State:  r.FormValue("state"),
        Code:   r.FormValue("code"),
        Issuer: r.FormValue("iss"),
        Error:  r.FormValue("error"),
    }
    if binding != nil {
        in.Binding = binding.Value
    }
    http.SetCookie(w, &http.Cookie{Name: "__Host-acme_oidc", Path: "/", MaxAge: -1, Secure: true, HttpOnly: true})

    res, err := a.OIDC.Callback(ctx, p, in)
    switch {
    case errors.Is(err, oidc.ErrProviderUnavailable):
        http.Error(w, "the identity provider is unavailable", http.StatusBadGateway)
        return
    case err != nil:
        // Invalid state, a refused code, a bad token: one answer for all.
        a.audit(ctx, ActionUserLogin, audit.OutcomeFailure, "oidc_rejected", audit.Actor{}, audit.Target{})
        http.Error(w, "sign-in failed", http.StatusUnauthorized)
        return
    }

    switch res.Purpose {
    case "login":
        a.oidcLogin(w, r, res)
    case "link", "reauth":
        a.oidcBound(w, r, res)
    default:
        http.Error(w, "sign-in failed", http.StatusUnauthorized)
    }
}

func (a *App) oidcLogin(w http.ResponseWriter, r *http.Request, res *oidc.Result) {
    ctx := r.Context()
    userID, found, err := a.Users.Federated(ctx, res.Claims.Issuer, res.Claims.Subject)
    if err != nil {
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    if !found {
        // First sign-in: create the user only if the rules allow it. Never
        // attach the identity to an existing account by e-mail address.
        if allowed, reason := a.JIT.Allow(res.Claims); !allowed {
            a.audit(ctx, ActionUserLogin, audit.OutcomeDenied, reason, audit.Actor{Name: res.Claims.Email}, audit.Target{})
            http.Error(w, "this account is not allowed to sign in", http.StatusForbidden)
            return
        }
        if userID, err = a.Users.CreateFederated(ctx, res.Claims); err != nil {
            http.Error(w, "unavailable", http.StatusServiceUnavailable)
            return
        }
        a.audit(ctx, ActionUserCreate, audit.OutcomeSuccess, "", audit.Actor{Kind: audit.KindUser, ID: userID}, audit.Target{Kind: "user", ID: userID})
    }
    // The provider's amr is only as good as the provider: trust it only if
    // you decided to. Otherwise a user with a local second factor must
    // still pass it, so they get a limited session.
    providerMFA := trustProviderAMR && slices.Contains(res.Claims.AMR, "mfa")
    u, found, err := a.Users.ByID(ctx, userID)
    if err != nil || !found {
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    // A browser that still holds an old session must not keep it.
    if old, ok := a.Cookie.Value(r); ok {
        _ = a.Sessions.Revoke(ctx, old, "replaced by login")
    }
    tok, s, err := a.Sessions.Create(ctx, session.CreateInput{
        UserID:    userID,
        Method:    "oidc",
        Provider:  res.Claims.Issuer,
        MFA:       providerMFA,
        Limited:   u.TOTPSealed != nil && !providerMFA,
        IP:        clientAddr(r),
        UserAgent: r.UserAgent(),
    })
    if err != nil {
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    http.SetCookie(w, a.Cookie.New(tok))
    a.audit(ctx, ActionUserLogin, audit.OutcomeSuccess, "", audit.Actor{Kind: audit.KindUser, ID: userID}, audit.Target{Kind: "session", ID: s.ID})
    if s.Limited {
        http.Redirect(w, r, "/login/mfa", http.StatusSeeOther)
        return
    }
    http.Redirect(w, r, res.ReturnTo, http.StatusSeeOther) // already reduced to a local path
}

// trustProviderAMR says whether you accept the identity providers' own
// multi-factor claim as your second factor. Decide it per provider.
const trustProviderAMR = false

// oidcBound finishes a link or re-authentication flow for the session that
// started it.
func (a *App) oidcBound(w http.ResponseWriter, r *http.Request, res *oidc.Result) {
    ctx := r.Context()
    s, ok := session.FromContext(ctx)
    tok, hasCookie := a.Cookie.Value(r)
    if !ok || !hasCookie || s.Limited || res.UserID != s.UserID || res.SessionID != s.ID {
        http.Error(w, "sign-in failed", http.StatusForbidden)
        return
    }
    in := session.RotateInput{Provider: res.Claims.Issuer}
    action := ActionUserReauth
    if res.Purpose == "link" {
        // Linking changes who can sign in: require a recent login first
        // (the link route is guarded by RequireRecent), then store it.
        action = ActionIdentityLink
        if err := a.Users.LinkFederated(ctx, s.UserID, res.Claims.Issuer, res.Claims.Subject); err != nil {
            http.Error(w, "this identity cannot be linked", http.StatusConflict)
            return
        }
    } else {
        // Callback already verified a fresh authentication at the provider.
        in.Reauthenticated = res.Reauth
    }
    newTok, s, err := a.Sessions.Rotate(ctx, tok, in)
    if err != nil {
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    http.SetCookie(w, a.Cookie.New(newTok))
    a.audit(ctx, action, audit.OutcomeSuccess, "", audit.Actor{Kind: audit.KindUser, ID: s.UserID}, audit.Target{Kind: "identity", ID: res.Claims.Issuer})
    http.Redirect(w, r, res.ReturnTo, http.StatusSeeOther)
}
```

Details worth keeping:

- Store flows in a shared database (`oidc.StateStore`) when more than one
  server handles requests, and give the client a sealer (done above) so
  the PKCE verifier is encrypted at rest. `oidc.NewMemoryStore` is for
  tests and one process.
- Guard the `link` route with `RequireRecent(false, ...)`: linking an
  identity is a privilege change.
- The provider's own multi-factor claim (`amr`) is only as good as the
  provider. The snippet above does not trust it
  (`trustProviderAMR`): a user with a local second factor gets a limited
  session and passes `/login/mfa` as after a password.
- Tests do not need a network: [Testing](../modules/auth/oidc/testing.md)
  describes the in-process identity provider in `oidctest`.

## OAuth for MCP clients

`auth/oauth` makes your application an OAuth 2.1 authorization server so
MCP clients can get tokens for your MCP endpoint. It owns the protocol
endpoints; **you** own the login, the consent page and the MCP endpoint.
Its `Handler` serves the metadata documents (RFC 8414 and 9728) and the
token, revocation and, when enabled, registration endpoints. The
authorization endpoint is yours, because only your application knows the
signed-in user:

```go
func (a *App) OAuthHandler() http.Handler {
    mux := http.NewServeMux()
    // The protocol endpoints: metadata, token, revoke. Cookies are not
    // used, and these routes never go through the session middleware.
    mux.Handle("/.well-known/", a.OAuth.Handler())
    mux.Handle("/oauth/token", a.OAuth.Handler())
    mux.Handle("/oauth/revoke", a.OAuth.Handler())
    mux.Handle("/oauth/register", a.OAuth.Handler())
    return mux
}

// Authorize is the authorization endpoint. It validates the request and
// parks it behind a handle; nothing is granted yet.
func (a *App) Authorize(w http.ResponseWriter, r *http.Request) {
    handle, oerr := a.OAuth.Authorize(r.Context(), clientAddr(r), oauth.AuthorizeParamsFromQuery(r.URL.Query()))
    if oerr != nil {
        if loc := oerr.RedirectURL(); loc != "" {
            http.Redirect(w, r, loc, http.StatusFound) // the client can handle the error
            return
        }
        http.Error(w, "invalid authorization request", http.StatusBadRequest) // untrusted client or redirect URI
        return
    }
    http.Redirect(w, r, "/oauth/consent?h="+url.QueryEscape(handle), http.StatusSeeOther)
}

// ConsentPage shows what is being asked. It is a browser route behind the
// session middleware, and a recent login is required before the user may
// approve anything.
func (a *App) ConsentPage(w http.ResponseWriter, r *http.Request) {
    req, err := a.OAuth.Request(r.Context(), r.FormValue("h"))
    if errors.Is(err, oauth.ErrUnknownRequest) {
        http.Error(w, "this request has expired", http.StatusGone)
        return
    }
    if err != nil {
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    s, _ := session.FromContext(r.Context())
    // Show the redirect host first: it is what identifies the client. The
    // name and the URI are text from the client, so escape both (with
    // html/template, which does it for you, in a real page).
    host := req.RedirectURI
    if u, err := url.Parse(req.RedirectURI); err == nil && u.Host != "" {
        host = u.Host
    }
    fmt.Fprintf(w, "%s (called %s) wants %d scope(s). csrf=%s", html.EscapeString(host), html.EscapeString(req.ClientName), len(req.Scopes), a.Sessions.CSRFToken(s))
}

// ConsentDecide records the decision. The user ID comes from the session,
// never from the request. A double click fails with ErrUnknownRequest.
func (a *App) ConsentDecide(w http.ResponseWriter, r *http.Request) {
    ctx := r.Context()
    s, _ := session.FromContext(ctx)
    redirect, err := a.OAuth.Decide(ctx, r.FormValue("h"), s.UserID, r.FormValue("approve") == "yes", Scope{Perms: []string{"read"}})
    switch {
    case errors.Is(err, oauth.ErrUnknownRequest):
        http.Error(w, "this request has expired", http.StatusGone)
        return
    case err != nil:
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    http.Redirect(w, r, redirect, http.StatusSeeOther) // back to the client with a 60-second code
}
```

Mount the consent routes in the browser mux with step-up, so that an
approval needs a recent login:

```go
func (a *App) consentRoutes(browser *http.ServeMux) {
    // Authorize needs no session: it only parks the request. The consent
    // routes below need one.
    browser.Handle("GET /oauth/authorize", http.HandlerFunc(a.Authorize))
    browser.Handle("GET /oauth/consent", requireSession(a.RequireRecent(false, http.HandlerFunc(a.ConsentPage))))
    browser.Handle("POST /oauth/consent", requireSession(a.RequireRecent(false, http.HandlerFunc(a.ConsentDecide))))
}
```

The MCP endpoint accepts both credentials, so it routes on the token
prefix, which is why the two formats differ (`acme_pat_` and `acme_at_`).
Routing stays in the application. A refusal carries the challenge that
points the client at the resource metadata:

```go
func (a *App) mcp(w http.ResponseWriter, r *http.Request) {
    ctx := r.Context()
    // The same flood limit for both credentials; the token path below
    // applies it again inside APIAuth under its own key.
    if ok, wait := a.Flood.Allow("mcp:" + ratelimit.IPKey(clientAddr(r))); !ok {
        w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
        http.Error(w, "too many requests", http.StatusTooManyRequests)
        return
    }
    raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
    if !ok {
        w.Header().Set("WWW-Authenticate", a.OAuth.Challenge())
        http.Error(w, "unauthorized", http.StatusUnauthorized)
        return
    }
    switch {
    case strings.HasPrefix(raw, apiTokens.Prefix()):
        a.APIAuth(http.HandlerFunc(a.api)).ServeHTTP(w, r)
    default:
        g, err := a.OAuth.Authenticate(ctx, raw)
        switch {
        case errors.Is(err, oauth.ErrInvalidToken):
            w.Header().Set("WWW-Authenticate", a.OAuth.Challenge())
            http.Error(w, "unauthorized", http.StatusUnauthorized)
        case err != nil:
            http.Error(w, "unavailable", http.StatusServiceUnavailable) // a store outage is not a refusal
        default:
            ctx = audit.WithActor(ctx, audit.Actor{Kind: audit.KindUser, ID: g.UserID})
            ctx = audit.WithMeta(ctx, audit.Meta{Via: "mcp"})
            fmt.Fprintf(w, "mcp as %s with %v", g.UserID, g.Scope.Perms)
        }
    }
}
```

Defaults worth knowing before you open it to the world: authorization
codes live 60 seconds; presenting a used refresh token revokes the whole
grant, with no grace period by default (`WithRefreshRepeat` accepts a
repeated one again); clients registered by Client ID Metadata
Documents are fetched through `netpolicy` (https and public addresses
only); statically configured clients are supported but off until you
add them; dynamic registration is off until you call `WithDCR` and, once
on, keeps at most 500 clients that no user has approved. The redirect URI
rules accept https, and for local clients only the loopback addresses
`127.0.0.1` and `[::1]`. See the
[setup](../modules/auth/oauth/setup.md),
[client](../modules/auth/oauth/clients.md) and
[consent](../modules/auth/oauth/consent.md) guides, and let users list and
revoke grants from their settings page with `Grants` and `RevokeGrant`.

## The shared audit catalogue

Every module reports through a hook, and each hook has its own event type
(`session.EventCreated` and so on). The action names below
are **this guide's convention**, not something the modules emit: only the
six `keyring.*` names come from a module. Converting them all to one vocabulary, with one recorder, is what makes
the audit trail searchable: one list of action names, always
`noun.verb` in lowercase, with the outcome carried by the outcome field
rather than in the name. Keep the names in one place:

```go
// The audit action catalogue. Queries and alerts match on these strings:
// add to the list, do not rename.
const (
    ActionUserLogin       = "user.login"        // password or OIDC sign-in
    ActionUserCreate      = "user.create"       // first OIDC sign-in created the user
    ActionUserReauth      = "user.reauth"       // password or OIDC step-up
    ActionMFAVerify       = "mfa.verify"        // second factor at sign-in or step-up
    ActionRecoveryCodeUse = "recovery_code.use" // a recovery code was redeemed
    ActionIdentityLink    = "identity.link"     // an OIDC identity was linked

    ActionSessionCreate     = "session.create"
    ActionSessionReject     = "session.reject"
    ActionSessionRotate     = "session.rotate"
    ActionSessionRevoke     = "session.revoke"
    ActionSessionRevokeUser = "session.revoke_user"
    ActionSessionTouch      = "session.touch" // failure only: last use was not saved
    ActionSessionPurge      = "session.purge"

    ActionTokenCreate = "token.create"
    ActionTokenReject = "token.reject"
    ActionTokenRevoke = "token.revoke"
    ActionTokenTouch  = "token.touch" // failure only

    ActionOAuthClientRegister = "oauth.client_register"
    ActionOAuthClientEvict    = "oauth.client_evict"
    ActionOAuthAuthorize      = "oauth.authorize"
    ActionOAuthApprove        = "oauth.approve"
    ActionOAuthDeny           = "oauth.deny"
    ActionOAuthTokenIssue     = "oauth.token_issue"
    ActionOAuthTokenRefresh   = "oauth.token_refresh"
    ActionOAuthRefreshRepeat  = "oauth.refresh_repeated"
    ActionOAuthReject         = "oauth.reject"
    ActionOAuthReuse          = "oauth.reuse_detected"
    ActionOAuthRevoke         = "oauth.revoke"
)

// audit records an event the application itself decided on.
func (a *App) audit(ctx context.Context, action string, outcome audit.Outcome, reason string, actor audit.Actor, target audit.Target) {
    a.Audit.Emit(ctx, audit.Event{Action: action, Outcome: outcome, Reason: reason, Actor: actor, Target: target})
}
```

The three adapters turn the modules' events into catalogue entries. They
are small on purpose: the modules already keep tokens, codes and digests
out of their events, and the adapters add nothing but names.

```go
func sessionAudit(rec *audit.Recorder) func(context.Context, session.Event) {
    return func(ctx context.Context, e session.Event) {
        ev := audit.Event{Time: e.At, Target: audit.Target{Kind: "session", ID: e.SessionID}}
        if e.UserID != "" { // empty for malformed and unknown tokens
            ev.Actor = audit.Actor{Kind: audit.KindUser, ID: e.UserID}
        }
        switch e.Type {
        case session.EventCreated:
            ev.Action = ActionSessionCreate
        case session.EventRejected:
            ev.Action, ev.Outcome, ev.Reason = ActionSessionReject, audit.OutcomeDenied, string(e.Reason)
            if e.Err != nil { // a refused rotation left its new session stored
                ev.Details = map[string]any{"cleanup_failed": true}
            }
        case session.EventRotated:
            ev.Action = ActionSessionRotate
            ev.Details = map[string]any{"previous_id": e.PreviousID}
        case session.EventRevoked:
            ev.Action = ActionSessionRevoke
            ev.Details = map[string]any{"reason": e.Detail}
        case session.EventRevokedUser:
            ev.Action = ActionSessionRevokeUser
            ev.Details = map[string]any{"count": e.Count, "reason": e.Detail}
            if e.Err != nil { // half done: count may be short, revoke again
                ev.Outcome, ev.Reason = audit.OutcomeFailure, "store_error"
            }
        case session.EventTouchFailed:
            ev.Action, ev.Outcome, ev.Reason = ActionSessionTouch, audit.OutcomeFailure, "store_error"
        case session.EventPurged:
            ev.Action = ActionSessionPurge
            ev.Actor = audit.Actor{Kind: audit.KindSystem, ID: "session-purge"}
            ev.Target = audit.Target{}
            ev.Details = map[string]any{"count": e.Count}
        default:
            return
        }
        rec.Emit(ctx, ev)
    }
}

func tokenAudit(rec *audit.Recorder) func(context.Context, token.Event) {
    return func(ctx context.Context, e token.Event) {
        ev := audit.Event{Time: e.At, Target: audit.Target{Kind: "token", ID: e.TokenID}}
        if e.OwnerID != "" {
            ev.Actor = audit.Actor{Kind: audit.KindUser, ID: e.OwnerID}
        }
        switch e.Type {
        case token.EventIssued:
            ev.Action = ActionTokenCreate
        case token.EventRejected:
            ev.Action, ev.Outcome, ev.Reason = ActionTokenReject, audit.OutcomeDenied, string(e.Reason)
        case token.EventRevoked:
            ev.Action = ActionTokenRevoke
        case token.EventTouchFailed:
            ev.Action, ev.Outcome, ev.Reason = ActionTokenTouch, audit.OutcomeFailure, "store_error"
        default:
            return // EventAuthenticated is every request: count it in metrics, not in the trail
        }
        rec.Emit(ctx, ev) // the context carries the request metadata, including the client address
    }
}

func oauthAudit(rec *audit.Recorder) func(context.Context, oauth.Event) {
    actions := map[oauth.EventType]string{
        oauth.EventClientRegistered: ActionOAuthClientRegister,
        oauth.EventClientEvicted:    ActionOAuthClientEvict,
        oauth.EventAuthorize:        ActionOAuthAuthorize,
        oauth.EventApproved:         ActionOAuthApprove,
        oauth.EventDenied:           ActionOAuthDeny,
        oauth.EventTokenIssued:      ActionOAuthTokenIssue,
        oauth.EventTokenRefreshed:   ActionOAuthTokenRefresh,
        oauth.EventRefreshRepeated:  ActionOAuthRefreshRepeat,
        oauth.EventRejected:         ActionOAuthReject,
        oauth.EventReuseDetected:    ActionOAuthReuse,
        oauth.EventRevoked:          ActionOAuthRevoke,
    }
    return func(ctx context.Context, e oauth.Event) {
        action, ok := actions[e.Type]
        if !ok {
            return
        }
        ev := audit.Event{
            Time:    e.At,
            Action:  action,
            Reason:  e.Reason,
            Target:  audit.Target{Kind: "oauth_grant", ID: e.GrantID},
            Details: map[string]any{"client_id": e.ClientID},
        }
        if e.UserID != "" {
            ev.Actor = audit.Actor{Kind: audit.KindUser, ID: e.UserID}
        }
        if e.Type == oauth.EventRejected || e.Type == oauth.EventReuseDetected {
            ev.Outcome = audit.OutcomeDenied
        }
        rec.Emit(ctx, ev)
    }
}
```

Put the request's context to work: a small middleware at the front of the
whole application calls `audit.WithMeta` with the request ID, the client
address and the user agent, and every event recorded under that context
carries them, including those emitted from inside the modules' hooks.

### What each action means

| Action | Outcome | Actor | Target | Reason or details |
| ------ | ------- | ----- | ------ | ----------------- |
| `user.login` | success, failure, denied | the user; for a failed login only the typed name | session | `invalid_credentials`, `throttled`, `oidc_rejected`, or a JIT rule such as `email_domain` |
| `user.create` | success | the new user | user | |
| `user.reauth` | success, failure | the user | session | `invalid_credentials` |
| `mfa.verify` | success, failure | the user | session | `invalid_code` |
| `recovery_code.use` | success | the user | user | alert when it happens |
| `identity.link` | success | the user | identity (issuer) | |
| `session.create`, `session.rotate`, `session.revoke`, `session.revoke_user` | success | the user | session | rotate: `previous_id`; revoke: the revoke reason; revoke_user: `count` |
| `session.reject` | denied | the user, when known | session | `malformed`, `unknown`, `revoked`, `idle`, `expired` |
| `session.touch`, `token.touch` | failure | the user | session or token | `store_error`: the request still succeeded |
| `session.purge` | success | system | | `count` |
| `token.create`, `token.revoke` | success | the owner | token | |
| `token.reject` | denied | the owner, when known | token | `malformed`, `unknown`, `revoked`, `expired`, `address`, `owner` |
| `oauth.client_register`, `oauth.client_evict` | success | | | `client_id` |
| `oauth.authorize` | success | | grant | `client_id` |
| `oauth.approve`, `oauth.deny` | success | the user | grant | `client_id` |
| `oauth.token_issue`, `oauth.token_refresh` | success | the user | grant | `client_id` |
| `oauth.refresh_repeated` | success | the user | grant | `client_id`: a used refresh token was accepted again, only with `WithRefreshRepeat` |
| `oauth.reject` | denied | | | the OAuth error code |
| `oauth.reuse_detected` | denied | the user | grant | a code or refresh token was replayed, or two refresh tokens of one rotation were exchanged, and the grant was revoked: page someone |
| `oauth.revoke` | success | the user | grant | `client_id` |
| `keyring.key.create`, `keyring.key.rotate`, `keyring.key.retire`, `keyring.key.rewrap`, `keyring.canary.create`, `keyring.canary.rewrap` | success | system | key (purpose) | `version` |

Notes for operators:

- Alert on `oauth.reuse_detected`, `recovery_code.use` and bursts of
  `user.login` with outcome `denied` (throttling).
- `session.reject` and `token.reject` can be frequent and noisy. Keep
  them if you want to see attacks, or sample them.
- Details never carry tokens, codes, secrets or digests. Keep it that way
  in your own events, and add a details filter to the recorder
  (`audit.WithDetailsFilter`) as a safety net.
- For actions that must never happen unaudited, call `Record` and fail
  the action when it errors; the hooks above use `Emit`, which logs write
  failures through the recorder's logger and never blocks the request.

## Where to go next

- Each module's *threat model* guide lists what it defends against and
  what it leaves to you:
  [password](../modules/auth/password/threat-model.md),
  [otp](../modules/auth/otp/threat-model.md),
  [session](../modules/auth/session/threat-model.md),
  [token](../modules/auth/token/threat-model.md),
  [oidc](../modules/auth/oidc/threat-model.md),
  [oauth](../modules/auth/oauth/threat-model.md).
- Storage: every module has a *storage* guide and a conformance test
  package for the store you implement over your database.
- Tests: each module ships an in-memory store; pass a fixed clock and
  random source instead of sleeping or reaching for the network.
