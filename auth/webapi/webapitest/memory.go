package webapitest

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

// MemoryStore is an in-memory [webapi.UserStore]. Create users with Add or
// let first SSO sign-ins create them. The zero value is ready to use and safe
// for concurrent use.
//
// Its account writes call the [webapi.ChangeCheck] in their context under the
// store's lock, with a nil Querier. A function of session.WithCheck or a
// session audit hook runs during that call, so it must not call the
// MemoryStore: it would block on the lock.
//
// The same writes, CreateFederated and UseRecoveryCode call the
// [webapi.ChangeRecord] in their context the same way: under the lock, with a
// nil Querier, after everything that can refuse the write, and they change
// nothing when it fails. The sink of the audit recorder runs during that call,
// so it must not call the MemoryStore.
type MemoryStore struct {
	mu         sync.Mutex
	users      map[string]*webapi.User
	identities map[[2]string]string
	linked     map[[2]string]linkInfo
	codes      map[string][]*code
	seq        int
	// OnCreate, when set, is called with each federated user after it is
	// created, under the store's lock, so a test can grant it a role.
	OnCreate func(webapi.User)
}

type linkInfo struct {
	n  int // order of linking
	at time.Time
}

type code struct {
	rc   webapi.RecoveryCode
	used bool
}

// Add stores u. It panics on an empty or duplicate ID or username: a test
// setup error.
func (s *MemoryStore) Add(u webapi.User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.add(u)
}

func (s *MemoryStore) add(u webapi.User) {
	if s.users == nil {
		s.users = map[string]*webapi.User{}
		s.identities = map[[2]string]string{}
		s.linked = map[[2]string]linkInfo{}
		s.codes = map[string][]*code{}
	}
	if u.ID == "" || u.Username == "" || s.byName(u.Username) != nil || s.users[u.ID] != nil {
		panic("webapitest: empty or duplicate user ID or username")
	}
	s.users[u.ID] = &u
}

func (s *MemoryStore) byName(name string) *webapi.User {
	for _, u := range s.users {
		if u.Username == name {
			return u
		}
	}
	return nil
}

// User returns the current state of a user, for assertions.
func (s *MemoryStore) User(id string) (webapi.User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return webapi.User{}, false
	}
	return clone(*u), true
}

func clone(u webapi.User) webapi.User {
	u.TOTPSecret = bytes.Clone(u.TOTPSecret)
	return u
}

// UnusedCodes returns how many recovery codes the user has left.
func (s *MemoryStore) UnusedCodes(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.codes[id] {
		if !c.used {
			n++
		}
	}
	return n
}

// check runs the [webapi.ChangeCheck] of ctx, if any, on the account of
// userID as it is. The caller holds s.mu, so the account cannot change before
// the write.
func (s *MemoryStore) check(ctx context.Context, userID string) error {
	check, ok := webapi.ChangeCheckFrom(ctx)
	if !ok {
		return nil
	}
	var now webapi.User // zero for a missing account
	if u, ok := s.users[userID]; ok {
		now = clone(*u)
	}
	if err := check(ctx, nil, now); err != nil {
		return fmt.Errorf("webapitest: %w", err)
	}
	return nil
}

// record runs the [webapi.ChangeRecord] of ctx, if any. The caller holds s.mu,
// has established that the write changes something, and writes nothing when
// this fails.
func (s *MemoryStore) record(ctx context.Context, stored webapi.Stored) error {
	record, ok := webapi.ChangeRecordFrom(ctx)
	if !ok {
		return nil
	}
	if err := record(ctx, nil, stored); err != nil {
		return fmt.Errorf("webapitest: %w", err)
	}
	return nil
}

func notFound(what string) error { return fmt.Errorf("%s: %w", what, webapi.ErrNotFound) }

// UserByUsername implements [webapi.UserStore].
func (s *MemoryStore) UserByUsername(_ context.Context, username string) (webapi.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.byName(username); u != nil {
		return clone(*u), nil
	}
	return webapi.User{}, notFound("user")
}

// UserByID implements [webapi.UserStore].
func (s *MemoryStore) UserByID(_ context.Context, id string) (webapi.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.users[id]; ok {
		return clone(*u), nil
	}
	return webapi.User{}, notFound("user")
}

// UserByIdentity implements [webapi.UserStore].
func (s *MemoryStore) UserByIdentity(_ context.Context, issuer, subject string) (webapi.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.identities[[2]string{issuer, subject}]; ok {
		return clone(*s.users[id]), nil
	}
	return webapi.User{}, notFound("identity")
}

// CreateFederated implements [webapi.UserStore]: the username is the
// preferred_username claim or "sso-<n>". For an identity that is already
// linked it calls [webapi.ReportExisting].
func (s *MemoryStore) CreateFederated(ctx context.Context, c oidc.Claims) (webapi.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.identities[[2]string{c.Issuer, c.Subject}]; ok {
		webapi.ReportExisting(ctx)
		return clone(*s.users[id]), nil
	}
	s.seq++
	name := strings.ToLower(c.PreferredUsername)
	if name == "" || s.byName(name) != nil {
		name = "sso-" + strconv.Itoa(s.seq)
	}
	u := webapi.User{ID: "sso-user-" + strconv.Itoa(s.seq), Username: name, DisplayName: c.Name}
	if err := s.record(ctx, webapi.Stored{ID: u.ID, Name: u.Username}); err != nil {
		return webapi.User{}, err
	}
	s.add(u)
	s.identities[[2]string{c.Issuer, c.Subject}] = u.ID
	s.linked[[2]string{c.Issuer, c.Subject}] = linkInfo{n: s.seq, at: time.Now().UTC().Truncate(time.Microsecond)}
	if s.OnCreate != nil {
		s.OnCreate(u)
	}
	return u, nil
}

// ReplacePasswordHash implements [webapi.UserStore].
func (s *MemoryStore) ReplacePasswordHash(ctx context.Context, userID, oldHash, newHash string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("webapitest: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, userID); err != nil {
		return false, err
	}
	u, ok := s.users[userID]
	if !ok || u.PasswordHash != oldHash {
		return false, nil
	}
	if err := s.record(ctx, webapi.Stored{}); err != nil {
		return false, err
	}
	u.PasswordHash = newHash
	return true, nil
}

// BeginTOTP implements [webapi.UserStore].
func (s *MemoryStore) BeginTOTP(ctx context.Context, userID string, secret []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, userID); err != nil {
		return err
	}
	u, ok := s.users[userID]
	switch {
	case !ok:
		return notFound("user")
	case u.TOTPEnabled:
		return webapi.ErrTOTPEnabled
	}
	if err := s.record(ctx, webapi.Stored{}); err != nil {
		return err
	}
	u.TOTPSecret = bytes.Clone(secret)
	return nil
}

// EnableTOTP implements [webapi.UserStore].
func (s *MemoryStore) EnableTOTP(ctx context.Context, userID string, secret []byte, step int64, recovery [][]byte) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, userID); err != nil {
		return false, err
	}
	u, ok := s.users[userID]
	if !ok || u.TOTPEnabled || len(u.TOTPSecret) == 0 || !bytes.Equal(u.TOTPSecret, secret) {
		return false, nil
	}
	if err := s.record(ctx, webapi.Stored{}); err != nil {
		return false, err
	}
	u.TOTPEnabled, u.TOTPLastStep = true, step
	s.replaceCodes(userID, recovery)
	return true, nil
}

// DisableTOTP implements [webapi.UserStore].
func (s *MemoryStore) DisableTOTP(ctx context.Context, userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, userID); err != nil {
		return err
	}
	u, ok := s.users[userID]
	if !ok {
		return notFound("user")
	}
	if u.TOTPEnabled || u.TOTPSecret != nil || u.TOTPLastStep != 0 || len(s.codes[userID]) > 0 {
		if err := s.record(ctx, webapi.Stored{}); err != nil {
			return err
		}
	}
	u.TOTPEnabled, u.TOTPSecret, u.TOTPLastStep = false, nil, 0
	delete(s.codes, userID)
	return nil
}

// AdvanceTOTPStep implements [webapi.UserStore].
func (s *MemoryStore) AdvanceTOTPStep(ctx context.Context, userID string, prev, next int64) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("webapitest: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[userID]
	if !ok || u.TOTPLastStep != prev {
		return false, nil
	}
	u.TOTPLastStep = next
	return true, nil
}

// UnusedRecoveryCodes implements [webapi.UserStore].
func (s *MemoryStore) UnusedRecoveryCodes(_ context.Context, userID string) ([]webapi.RecoveryCode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []webapi.RecoveryCode
	for _, c := range s.codes[userID] {
		if !c.used {
			out = append(out, webapi.RecoveryCode{ID: c.rc.ID, Digest: bytes.Clone(c.rc.Digest)})
		}
	}
	return out, nil
}

// UseRecoveryCode implements [webapi.UserStore].
func (s *MemoryStore) UseRecoveryCode(ctx context.Context, userID, codeID string, digest []byte) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("webapitest: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.codes[userID] {
		if c.rc.ID == codeID && bytes.Equal(c.rc.Digest, digest) {
			if c.used {
				return false, nil
			}
			if err := s.record(ctx, webapi.Stored{}); err != nil {
				return false, err
			}
			c.used = true
			return true, nil
		}
	}
	return false, nil
}

// ReplaceRecoveryCodes implements [webapi.UserStore].
func (s *MemoryStore) ReplaceRecoveryCodes(ctx context.Context, userID string, digests [][]byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, userID); err != nil {
		return err
	}
	if _, ok := s.users[userID]; !ok {
		return notFound("user")
	}
	if err := s.record(ctx, webapi.Stored{}); err != nil {
		return err
	}
	s.replaceCodes(userID, digests)
	return nil
}

func (s *MemoryStore) replaceCodes(userID string, digests [][]byte) {
	list := make([]*code, len(digests))
	for i, d := range digests {
		s.seq++
		list[i] = &code{rc: webapi.RecoveryCode{ID: strconv.Itoa(s.seq), Digest: bytes.Clone(d)}}
	}
	s.codes[userID] = list
}

// LinkIdentity implements [webapi.IdentityLinker].
func (s *MemoryStore) LinkIdentity(ctx context.Context, userID, issuer, subject string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("webapitest: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, userID); err != nil {
		return err
	}
	if _, ok := s.users[userID]; !ok {
		return notFound("user")
	}
	key := [2]string{issuer, subject}
	if owner, ok := s.identities[key]; ok {
		if owner == userID {
			return nil
		}
		return webapi.ErrIdentityLinked
	}
	if err := s.record(ctx, webapi.Stored{}); err != nil {
		return err
	}
	s.seq++
	s.identities[key] = userID
	s.linked[key] = linkInfo{n: s.seq, at: time.Now().UTC().Truncate(time.Microsecond)}
	return nil
}

// UnlinkIdentity implements [webapi.IdentityLinker].
func (s *MemoryStore) UnlinkIdentity(ctx context.Context, userID, issuer, subject string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("webapitest: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, userID); err != nil {
		return err
	}
	key := [2]string{issuer, subject}
	if s.identities[key] == userID {
		if u := s.users[userID]; u != nil && u.PasswordHash == "" {
			held := 0
			for _, owner := range s.identities {
				if owner == userID {
					held++
				}
			}
			if held < 2 {
				return webapi.ErrLastSignInMethod
			}
		}
		if err := s.record(ctx, webapi.Stored{}); err != nil {
			return err
		}
		delete(s.identities, key)
		delete(s.linked, key)
	}
	return nil
}

// Identities implements [webapi.IdentityLinker].
func (s *MemoryStore) Identities(ctx context.Context, userID string) ([]webapi.Identity, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("webapitest: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var keys [][2]string
	for k, owner := range s.identities {
		if owner == userID {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b [2]string) int { return s.linked[a].n - s.linked[b].n })
	out := make([]webapi.Identity, 0, len(keys))
	for _, k := range keys {
		out = append(out, webapi.Identity{Issuer: k[0], Subject: k[1], LinkedAt: s.linked[k].at})
	}
	return out, nil
}

var (
	_ webapi.UserStore      = (*MemoryStore)(nil)
	_ webapi.IdentityLinker = (*MemoryStore)(nil)
)
