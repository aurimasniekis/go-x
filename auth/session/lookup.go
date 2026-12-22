package session

import (
	"context"
	"errors"
	"fmt"
)

// IDStore is a [Store] that can look a session up by its ID. It is
// optional: without it [Manager.ValidateID] returns
// [ErrIDUnsupported]. [MemoryStore] implements it.
type IDStore interface {
	Store
	// ByID returns the session with the given ID, revoked or not. It
	// returns an error wrapping [ErrNotFound] when there is none.
	ByID(ctx context.Context, id string) (Session, error)
}

// ValidateID is [Manager.Validate] for a session ID instead of a token:
// it returns the session if it is not revoked, idle or expired and the
// function of [WithCheck] accepts it. Use it for things that act on
// behalf of a session and stored its ID, such as an upload link or an
// OAuth connection, so that they stop when the session does. Like
// Validate it does not record a use, so it does not keep the session
// alive.
//
// A session ID is not a credential: it is not secret. Pass only an ID
// your server stored itself after authorizing it; never sign a request
// in because it names an ID. Rotation gives a session a new ID and ends
// the old one, so move stored IDs to the new one when you rotate.
// [Session.Limited] is not checked here either: test it if it matters.
//
// The returned session has no CSRF secret ([Manager.CSRFToken] returns
// "" for it); it works with [Manager.Watch].
//
// It returns [ErrUnauthorized], unwrapped, when the session is unknown
// or refused, [ErrIDUnsupported] when the store does not implement
// [IDStore], and store and check errors wrapped, as "could not check".
func (m *Manager) ValidateID(ctx context.Context, id string) (Session, error) {
	is, ok := m.st.(IDStore)
	if !ok {
		return Session{}, ErrIDUnsupported
	}
	gen := m.revs.Generation() // before the lookup: see Revocations.Watch
	if id == "" {
		m.reject(ctx, ReasonUnknown, nil)
		return Session{}, ErrUnauthorized
	}
	s, err := is.ByID(ctx, id)
	if errors.Is(err, ErrNotFound) {
		m.reject(ctx, ReasonUnknown, nil)
		return Session{}, ErrUnauthorized
	}
	if err != nil {
		return Session{}, fmt.Errorf("session: lookup: %w", err)
	}
	if err := m.accept(ctx, &s); err != nil {
		return Session{}, err
	}
	s.csrf, s.gen = nil, gen
	return s, nil
}
