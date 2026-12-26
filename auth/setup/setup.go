package setup

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/ratelimit"
)

var (
	// ErrDone means that setup is over: a user already exists. The errors of
	// [Setup.NewToken] and [Setup.Complete] that wrap it have the apperr code
	// conflict. [Users.CreateFirst] must wrap it when it refuses because a
	// user exists.
	ErrDone = errors.New("setup: a user already exists")
	// ErrToken means that the token given to [Setup.Complete] is not the
	// current one, or that no token was made. The error that wraps it has the
	// apperr code forbidden.
	ErrToken = errors.New("setup: wrong token")
	// ErrInvalidOption is returned by [New] for a nil argument or an invalid
	// option, and by the methods of the zero [Setup].
	ErrInvalidOption = errors.New("setup: invalid option")
)

const (
	// tokenSize is the number of random bytes in a token.
	tokenSize = 32
	// keyPrefix keeps the throttle keys apart from other users of the store.
	keyPrefix = "setup:"
	// resolveTimeout bounds recording the outcome of an attempt, which must
	// happen even when the client has gone.
	resolveTimeout = 5 * time.Second
)

// Users is the part of the application's user store that setup needs. I is
// the input that describes the administrator, such as a name and a password.
type Users[I any] interface {
	// HasUsers reports whether any user exists, disabled ones included.
	HasUsers(ctx context.Context) (bool, error)
	// CreateFirst creates the first user, an administrator, from in. It must
	// check that no user exists and create the user as one atomic step, and
	// return an error wrapping [ErrDone] when a user exists: that is what
	// decides between parallel requests. A transaction alone may not be
	// enough: the database must also serialize the check and the insert, as
	// PostgreSQL does not by default. It validates in, and its errors reach
	// the caller of [Setup.Complete].
	CreateFirst(ctx context.Context, in I) error
}

// Option configures a [Setup].
type Option func(*config)

type config struct {
	rand io.Reader
}

// WithRand sets the source of the random bytes of tokens. The default is
// crypto/rand.Reader; replace it only in tests. A nil reader makes [New]
// return [ErrInvalidOption].
func WithRand(r io.Reader) Option {
	return func(c *config) { c.rand = r }
}

// Setup creates the first user of an installation for whoever holds the
// one-time token. It keeps the digest of the token in memory, so it belongs
// to one process.
//
// A Setup is safe for concurrent use and must not be copied after first use.
// The zero Setup returns [ErrInvalidOption] from every method: create one
// with [New].
type Setup[I any] struct {
	users    Users[I]
	throttle *ratelimit.Backoff
	rand     io.Reader

	mu     sync.Mutex // guards the fields below and reads of rand
	digest [sha256.Size]byte
	issued bool
}

// New returns a Setup that creates the first user in users and throttles
// wrong tokens with throttle, whose keys it prefixes with "setup:", so the
// throttle and its store can be shared with other checks. Options:
// [WithRand].
//
// New returns an error wrapping [ErrInvalidOption] when users or throttle
// is nil, or an option is invalid. It makes no token: call [Setup.NewToken].
func New[I any](users Users[I], throttle *ratelimit.Backoff, opts ...Option) (*Setup[I], error) {
	c := config{rand: rand.Reader}
	for _, o := range opts {
		if o == nil {
			return nil, fmt.Errorf("%w: nil option", ErrInvalidOption)
		}
		o(&c)
	}
	switch {
	case users == nil:
		return nil, fmt.Errorf("%w: nil users", ErrInvalidOption)
	case throttle == nil:
		return nil, fmt.Errorf("%w: nil throttle", ErrInvalidOption)
	case c.rand == nil:
		return nil, fmt.Errorf("%w: nil random source", ErrInvalidOption)
	}
	return &Setup[I]{users: users, throttle: throttle, rand: c.rand}, nil
}

// NewToken makes a new token of 32 random bytes, as 43 characters of
// unpadded URL-safe base64, and replaces the previous one. Only its digest is
// kept, so the token cannot be read again: show it to the operator now.
//
// It returns an error wrapping [ErrDone] once a user exists, and wraps the
// errors of [Users.HasUsers] and of the random source. On such an error no
// token is made, and after a failure of the store or the random source the
// previous token, if any, stays valid.
func (s *Setup[I]) NewToken(ctx context.Context) (string, error) {
	required, err := s.Required(ctx)
	if err != nil {
		return "", err
	}
	if !required {
		return "", done(ErrDone)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw := make([]byte, tokenSize)
	if _, err := io.ReadFull(s.rand, raw); err != nil {
		return "", fmt.Errorf("setup: make token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	s.digest = sha256.Sum256([]byte(token))
	s.issued = true
	return token, nil
}

// Required reports whether setup is open, that is, whether no user exists.
// It asks [Users.HasUsers] every time, so a user created elsewhere, such as
// by a command line tool, closes setup, and it then forgets the token.
//
// On an error from the store it returns false and the error, wrapped.
func (s *Setup[I]) Required(ctx context.Context) (bool, error) {
	if s.users == nil {
		return false, fmt.Errorf("%w: the zero Setup; use New", ErrInvalidOption)
	}
	has, err := s.users.HasUsers(ctx)
	if err != nil {
		return false, fmt.Errorf("setup: check for users: %w", err)
	}
	if has {
		s.forget()
	}
	return !has, nil
}

// Complete creates the first user from in, if token is the current token.
// client is the throttle key of the client's network: make it with
// [ratelimit.IPKey] from the connection's address, or from a header only
// when a trusted proxy set it. An address the client chooses lets it guess
// without limit, and clients with an empty key share one limit.
//
// It does, in this order, and stops at the first failure:
//
//  1. Check that no user exists ([Setup.Required]); otherwise the error
//     wraps [ErrDone].
//  2. Ask the throttle; a blocked client gets an apperr rate_limited error
//     with RetryAfter, without the token being looked at.
//  3. Compare the token in constant time; a wrong one is counted against
//     client and the error wraps [ErrToken]. Nothing else counts.
//  4. Call [Users.CreateFirst]. Its error is returned, wrapped, and the token
//     stays usable, so an invalid password can be corrected. An error
//     wrapping [ErrDone], as the loser of parallel requests gets, forgets
//     the token, and so does success.
//
// An error of [Users.HasUsers] or of the throttle's store refuses the
// request before [Users.CreateFirst] is called.
func (s *Setup[I]) Complete(ctx context.Context, client, token string, in I) error {
	required, err := s.Required(ctx)
	if err != nil {
		return err
	}
	if !required {
		return done(ErrDone)
	}
	if err := s.check(ctx, keyPrefix+client, token); err != nil {
		return err
	}
	if err := s.users.CreateFirst(ctx, in); err != nil {
		err = fmt.Errorf("setup: create first user: %w", err)
		if errors.Is(err, ErrDone) {
			s.forget()
			return done(err)
		}
		return err
	}
	s.forget()
	return nil
}

// check is the throttled comparison of token. The attempt is resolved before
// check returns, so creating the user never counts against the client.
func (s *Setup[I]) check(ctx context.Context, key, token string) error {
	attempt, err := s.throttle.Attempt(ctx, key)
	if err != nil {
		return fmt.Errorf("setup: throttle: %w", err)
	}
	if !attempt.Allowed {
		e := apperr.New(apperr.CodeRateLimited, "too many attempts, wait and try again")
		e.RetryAfter = max(attempt.RetryAfter, time.Second)
		return e
	}
	ok := s.matches(token)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resolveTimeout)
	defer cancel()
	if ok {
		if err := attempt.Succeed(ctx, key); err != nil {
			return fmt.Errorf("setup: throttle: %w", err)
		}
		return nil
	}
	wrong := apperr.Wrap(apperr.CodeForbidden, ErrToken, "wrong setup token")
	if err := attempt.Fail(ctx); err != nil {
		return errors.Join(wrong, fmt.Errorf("setup: throttle: %w", err))
	}
	return wrong
}

func (s *Setup[I]) matches(token string) bool {
	sum := sha256.Sum256([]byte(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	equal := subtle.ConstantTimeCompare(sum[:], s.digest[:]) == 1
	return equal && s.issued
}

func (s *Setup[I]) forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.digest[:])
	s.issued = false
}

// done classifies an error that wraps [ErrDone].
func done(err error) error {
	return apperr.Wrap(apperr.CodeConflict, err, "setup is already done")
}
