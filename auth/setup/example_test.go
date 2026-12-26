package setup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/setup"
	"github.com/aurimasniekis/go-x/ratelimit"
)

type account struct {
	Name     string `json:"name"`
	Password string `json:"password"`
}

// directory is the application's user store. A real one is a database that
// checks and inserts in one transaction.
type directory struct {
	mu    sync.Mutex
	users []account
}

func (d *directory) HasUsers(context.Context) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.users) > 0, nil
}

func (d *directory) CreateFirst(_ context.Context, in account) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.users) > 0 {
		return setup.ErrDone
	}
	if len(in.Password) < 12 {
		return apperr.New(apperr.CodeInvalid, "the password needs 12 characters")
	}
	d.users = append(d.users, in)
	return nil
}

// routes serves GET /setup, which tells a UI whether to show the setup form,
// and POST /setup, which completes setup.
func routes(s *setup.Setup[account]) http.Handler {
	mux := http.NewServeMux()
	var problems apperr.ProblemWriter

	mux.HandleFunc("GET /setup", func(w http.ResponseWriter, r *http.Request) {
		// A cached answer could say that setup is open when it no longer is.
		w.Header().Set("Cache-Control", "no-store")
		required, err := s.Required(r.Context())
		if err != nil {
			_ = problems.Write(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"required": required})
	})

	mux.HandleFunc("POST /setup", func(w http.ResponseWriter, r *http.Request) {
		// The token goes in the body, never in the URL, which gets logged.
		var body struct {
			account

			Token string `json:"token"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			_ = problems.Write(w, r, apperr.Wrap(apperr.CodeInvalid, err, "invalid request body"))
			return
		}
		// RemoteAddr is the connection's address. Behind a proxy, take the
		// address only from a header that the trusted proxy sets.
		client := ratelimit.IPKey(r.RemoteAddr)
		if err := s.Complete(r.Context(), client, body.Token, body.account); err != nil {
			_ = problems.Write(w, r, err)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
	// Without this, any website the operator visits could post wrong tokens
	// from their browser and get their address throttled.
	return http.NewCrossOriginProtection().Handler(mux)
}

// A server with GET and POST /setup: the token is made at startup and given
// to the operator, and the request that presents it creates the
// administrator.
func Example() {
	ctx := context.Background()
	// A long-running server calls store.Prune now and then: it keeps an entry
	// for every client that sent a wrong token.
	store := &ratelimit.MemoryStore{}
	s, err := setup.New[account](&directory{}, ratelimit.NewBackoff(store))
	if err != nil {
		fmt.Println(err)
		return
	}
	token, err := s.NewToken(ctx)
	switch {
	case errors.Is(err, setup.ErrDone):
		// Already set up: there is nothing to show.
	case err != nil:
		fmt.Println(err)
		return
	default:
		// This package logs nothing: show the token to the operator, outside
		// structured logs, which may redact or ship it.
		fmt.Fprintln(os.Stderr, "no users yet; finish setup with this token:", token)
	}
	h := routes(s)

	call := func(method, body string) {
		r := httptest.NewRequestWithContext(ctx, method, "/setup", strings.NewReader(body))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if method == http.MethodGet {
			fmt.Println(method, w.Code, strings.TrimSpace(w.Body.String()))
			return
		}
		fmt.Println(method, w.Code)
	}
	post := func(token, password string) {
		body, err := json.Marshal(map[string]string{"token": token, "name": "alice", "password": password})
		if err != nil {
			fmt.Println(err)
			return
		}
		call(http.MethodPost, string(body))
	}

	call(http.MethodGet, "")
	post("a guess", "correct horse battery")
	post(token, "short")
	post(token, "correct horse battery")
	call(http.MethodGet, "")
	post(token, "correct horse battery")

	// Output:
	// GET 200 {"required":true}
	// POST 403
	// POST 422
	// POST 201
	// GET 200 {"required":false}
	// POST 409
}

// Required closes setup as soon as any user exists, however it was made.
func ExampleSetup_Required() {
	ctx := context.Background()
	d := &directory{}
	s, err := setup.New[account](d, ratelimit.NewBackoff(&ratelimit.MemoryStore{}))
	if err != nil {
		fmt.Println(err)
		return
	}
	before, err := s.Required(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := d.CreateFirst(ctx, account{Name: "bob", Password: "made on the command line"}); err != nil {
		fmt.Println(err)
		return
	}
	after, err := s.Required(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	_, err = s.NewToken(ctx)
	fmt.Println(before, after, errors.Is(err, setup.ErrDone))
	// Output: true false true
}
