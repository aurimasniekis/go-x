package oauthclient_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/aurimasniekis/go-x/auth/oauthclient"
)

func TestCallbackState(t *testing.T) {
	t.Parallel()
	for name, newStore := range stores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, newStore(t))
			ctx := t.Context()
			start := func() url.Values {
				u, err := e.m.Connect(ctx, owner, oauth2.SetAuthURLParam("prompt", "consent"))
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(u, "prompt=consent") {
					t.Fatalf("URL = %s", u)
				}
				return e.p.authorize(t, u)
			}
			invalid := func(who string, q url.Values) {
				t.Helper()
				if _, err := e.m.Callback(ctx, who, q); !errors.Is(err, oauthclient.ErrInvalidState) {
					t.Fatalf("Callback(%q, %v) = %v, want ErrInvalidState", who, q, err)
				}
			}
			invalid(owner, url.Values{"code": {"x"}})
			invalid(owner, url.Values{"state": {"unknown"}})
			invalid("", start())
			invalid("mallory", start())

			late := start()
			e.clock.Advance(oauthclient.DefaultFlowLifetime)
			invalid(owner, late)

			once := start()
			if _, err := e.m.Callback(ctx, owner, once); err != nil {
				t.Fatal(err)
			}
			invalid(owner, once)

			before := e.token(t)
			for errParam, want := range map[string]string{"access_denied": "access_denied", "<b>": "invalid_response", "": "invalid_response"} {
				q := start()
				q.Del("code")
				q.Set("error", errParam)
				_, err := e.m.Callback(ctx, owner, q)
				var ae *oauthclient.AuthorizationError
				if !errors.As(err, &ae) || ae.Code != want || !strings.Contains(ae.Error(), want) {
					t.Fatalf("Callback with error %q = %v", errParam, err)
				}
				invalid(owner, q)
			}
			if e.token(t) != before {
				t.Fatal("a failed connect changed the account")
			}
		})
	}
}

func TestDisconnect(t *testing.T) {
	t.Parallel()
	for name, newStore := range stores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, newStore(t))
			ctx := t.Context()
			if err := e.m.Disconnect(ctx, owner); !errors.Is(err, oauthclient.ErrNotConnected) {
				t.Fatalf("Disconnect = %v", err)
			}
			e.connect(t, owner)
			u, err := e.m.Connect(ctx, owner)
			if err != nil {
				t.Fatal(err)
			}
			pending := e.p.authorize(t, u)
			if err := e.m.Disconnect(ctx, owner); err != nil {
				t.Fatal(err)
			}
			e.p.set(func() {
				if len(e.p.revoked) != 1 || !strings.HasPrefix(e.p.revoked[0], "refresh_token:refresh-") {
					t.Errorf("revoked = %v", e.p.revoked)
				}
			})
			if _, err := e.m.Token(ctx, owner); !errors.Is(err, oauthclient.ErrNotConnected) {
				t.Fatalf("Token = %v", err)
			}
			if _, err := e.m.Callback(ctx, owner, pending); !errors.Is(err, oauthclient.ErrInvalidState) {
				t.Fatalf("pending flow survived: %v", err)
			}
		})
	}
}

func TestDisconnectRevocation(t *testing.T) {
	t.Parallel()
	t.Run("provider fails", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, oauthclient.NewMemoryStore())
		e.connect(t, owner)
		for status, attempts := range map[int]int{503: 2, 400: 0} {
			e.connect(t, owner)
			e.p.set(func() { e.p.failRevoke = status })
			before := len(e.clock.slept())
			err := e.m.Disconnect(t.Context(), owner)
			var te *oauthclient.TokenError
			if !errors.Is(err, oauthclient.ErrRevoke) || !errors.As(err, &te) || te.StatusCode != status || te.Op != "revoke" {
				t.Fatalf("Disconnect = %v", err)
			}
			if got := len(e.clock.slept()) - before; got != attempts {
				t.Fatalf("status %d: %d retries, want %d", status, got, attempts)
			}
			if _, err := e.m.Account(t.Context(), owner); !errors.Is(err, oauthclient.ErrNotConnected) {
				t.Fatalf("account kept: %v", err)
			}
		}
	})
	t.Run("public client and access token only", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, oauthclient.NewMemoryStore())
		cfg := e.p.config()
		cfg.ClientSecret = ""
		m, err := oauthclient.New(cfg, e.store, e.sealer, oauthclient.WithRevocationURL(e.p.srv.URL+"/revoke"))
		if err != nil {
			t.Fatal(err)
		}
		e.m = m
		e.p.set(func() { e.p.noRefresh = true })
		e.connect(t, owner)
		if err := m.Disconnect(t.Context(), owner); err != nil {
			t.Fatal(err)
		}
		e.p.set(func() {
			if len(e.p.revoked) != 1 || !strings.HasPrefix(e.p.revoked[0], "access_token:access-") ||
				!slices.Equal(e.p.basicAuth, []bool{false}) {
				t.Errorf("revoked = %v, basic = %v", e.p.revoked, e.p.basicAuth)
			}
		})
	})
	t.Run("not configured", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, oauthclient.NewMemoryStore(), oauthclient.WithRevocationURL(""))
		e.connect(t, owner)
		if err := e.m.Disconnect(t.Context(), owner); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("lost key", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, oauthclient.NewMemoryStore())
		e.connect(t, owner)
		e.sealer = newSealer(t)
		err := e.manager(t, e.store).Disconnect(t.Context(), owner)
		if !errors.Is(err, oauthclient.ErrRevoke) {
			t.Fatalf("Disconnect = %v", err)
		}
		if _, err := e.m.Account(t.Context(), owner); !errors.Is(err, oauthclient.ErrNotConnected) {
			t.Fatalf("account kept: %v", err)
		}
	})
}

func TestStoreErrors(t *testing.T) {
	t.Parallel()
	st := &flaky{Store: oauthclient.NewMemoryStore()}
	e := newEnv(t, st)
	ctx := t.Context()

	st.set("putflow", 1)
	if _, err := e.m.Connect(ctx, owner); !errors.Is(err, errBroken) {
		t.Fatalf("Connect = %v", err)
	}
	u, err := e.m.Connect(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	st.set("put", 1)
	if _, err := e.m.Callback(ctx, owner, e.p.authorize(t, u)); !errors.Is(err, errBroken) {
		t.Fatalf("Callback = %v", err)
	}
	e.connect(t, owner)
	st.set("get", 1)
	if _, err := e.m.Token(ctx, owner); !errors.Is(err, errBroken) {
		t.Fatalf("Token = %v", err)
	}
	st.set("get", 1)
	if _, err := e.m.Account(ctx, owner); !errors.Is(err, errBroken) {
		t.Fatalf("Account = %v", err)
	}
	st.set("delete", 1)
	if err := e.m.Disconnect(ctx, owner); !errors.Is(err, errBroken) {
		t.Fatalf("Disconnect = %v", err)
	}
	e.token(t)
	st.set("delete", 1)
	if err := e.m.Disconnect(ctx, "nobody"); !errors.Is(err, errBroken) {
		t.Fatalf("Disconnect = %v", err)
	}
	if _, err := e.m.Connect(ctx, ""); !errors.Is(err, oauthclient.ErrInvalidOption) {
		t.Fatalf("Connect with no owner = %v", err)
	}
}

func TestClient(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauthclient.NewMemoryStore())
	ctx := t.Context()
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "elsewhere:"+r.Header.Get("Authorization")) //nolint:gosec // a test server echoing its input
	}))
	t.Cleanup(elsewhere.Close)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			w.Header().Set("Location", "/")
			w.WriteHeader(http.StatusFound)
		case "/away":
			w.Header().Set("Location", elsewhere.URL)
			w.WriteHeader(http.StatusFound)
		default:
			_, _ = io.WriteString(w, r.Header.Get("Authorization")) //nolint:gosec // a test server echoing its input
		}
	}))
	t.Cleanup(api.Close)

	get := func(path string) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, api.URL+path, strings.NewReader("body"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := e.m.Client(owner).Do(req)
		if err != nil {
			return "", err
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		return string(b), err
	}
	if _, err := get("/"); !errors.Is(err, oauthclient.ErrNotConnected) {
		t.Fatalf("Get = %v", err)
	}
	e.connect(t, owner)
	want := "Bearer " + e.token(t)
	for path, expect := range map[string]string{"/": want, "/same": want, "/away": "elsewhere:"} {
		if got, err := get(path); err != nil || got != expect {
			t.Fatalf("Get(%s) = %q, %v; want %q", path, got, err, expect)
		}
	}
	tok, err := e.m.TokenSource(ctx, owner).Token()
	if err != nil || "Bearer "+tok.AccessToken != want {
		t.Fatalf("TokenSource = %v, %v", tok, err)
	}
	if e.m.Transport(owner, nil) == nil {
		t.Fatal("nil transport")
	}
}

type brokenSealer struct{}

func (brokenSealer) Seal(_, _ []byte) ([]byte, error) { return nil, errBroken }
func (brokenSealer) Open(_, _ []byte) ([]byte, error) { return nil, errBroken }

func TestNewValidates(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	sealer, store := newSealer(t), oauthclient.NewMemoryStore()
	noURL := p.config()
	noURL.Endpoint.TokenURL = ""
	tests := map[string]func() (*oauthclient.Manager, error){
		"nil config":   func() (*oauthclient.Manager, error) { return oauthclient.New(nil, store, sealer) },
		"nil store":    func() (*oauthclient.Manager, error) { return oauthclient.New(p.config(), nil, sealer) },
		"nil sealer":   func() (*oauthclient.Manager, error) { return oauthclient.New(p.config(), store, nil) },
		"no token URL": func() (*oauthclient.Manager, error) { return oauthclient.New(noURL, store, sealer) },
		"broken sealer": func() (*oauthclient.Manager, error) {
			return oauthclient.New(p.config(), store, brokenSealer{})
		},
	}
	for name, opt := range map[string]oauthclient.Option{
		"empty provider":   oauthclient.WithProvider(""),
		"nil clock":        oauthclient.WithClock(nil),
		"negative leeway":  oauthclient.WithLeeway(-1),
		"zero lifetime":    oauthclient.WithDefaultLifetime(0),
		"zero timeout":     oauthclient.WithTimeout(0),
		"zero flow":        oauthclient.WithFlowLifetime(0),
		"no attempts":      oauthclient.WithRetry(0, oauthclient.DefaultRetryPolicy()),
		"bad retry policy": oauthclient.WithRetry(1, oauthclientBadPolicy()),
	} {
		tests[name] = func() (*oauthclient.Manager, error) { return oauthclient.New(p.config(), store, sealer, opt) }
	}
	for name, fn := range tests {
		if m, err := fn(); m != nil || !errors.Is(err, oauthclient.ErrInvalidOption) {
			t.Errorf("%s: New = %v, %v", name, m, err)
		}
	}
	// A client that follows redirects on purpose is left alone.
	hc := &http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}
	cfg := p.config()
	if _, err := oauthclient.New(cfg, store, sealer, nil, oauthclient.WithHTTPClient(hc),
		oauthclient.WithLogger(nil), oauthclient.WithFlowLifetime(time.Minute), oauthclient.WithTimeout(time.Second)); err != nil {
		t.Fatal(err)
	}
	if cfg.Endpoint.AuthStyle != oauth2.AuthStyleAutoDetect {
		t.Fatal("New changed the caller's config")
	}
}
