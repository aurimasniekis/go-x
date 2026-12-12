package keyring

import (
	"context"
	"time"
)

// Option configures [Load] and [RotateWrapper].
type Option func(*config)

// config holds the options.
type config struct {
	now   func() time.Time
	audit func(context.Context, Event)
}

// newConfig applies opts over the defaults.
func newConfig(opts []Option) config {
	c := config{now: time.Now, audit: func(context.Context, Event) {}}
	for _, o := range opts {
		o(&c)
	}
	return c
}

// WithClock sets the clock that timestamps created and retired keys and
// audit events. The default is [time.Now]. A nil now is ignored.
func WithClock(now func() time.Time) Option {
	return func(c *config) {
		if now != nil {
			c.now = now
		}
	}
}

// WithAudit sets a hook called after every change to the stored keys:
// creation, rotation, retirement and rewrapping. It is called
// synchronously, after the store accepted the change, and must be safe for
// concurrent use. The default does nothing. A nil fn is ignored.
func WithAudit(fn func(ctx context.Context, e Event)) Option {
	return func(c *config) {
		if fn != nil {
			c.audit = fn
		}
	}
}

// Audit actions, the values of [Event.Action].
const (
	// ActionKeyCreate is recorded when [Load] or [Keyring.Reload]
	// creates the first key of a purpose.
	ActionKeyCreate = "keyring.key.create"
	// ActionKeyRotate is recorded when [Keyring.Rotate] creates a new
	// active version.
	ActionKeyRotate = "keyring.key.rotate"
	// ActionKeyRetire is recorded when [Keyring.Retire] retires a version.
	ActionKeyRetire = "keyring.key.retire"
	// ActionKeyRewrap is recorded when [RotateWrapper] rewraps a key under
	// a new key-encryption key.
	ActionKeyRewrap = "keyring.key.rewrap"
	// ActionCanaryCreate is recorded when [Load] creates the canary.
	ActionCanaryCreate = "keyring.canary.create"
	// ActionCanaryRewrap is recorded when [RotateWrapper] rewraps the
	// canary.
	ActionCanaryRewrap = "keyring.canary.rewrap"
)

// Event describes one change to the stored keys, for an audit log. It
// contains no key material.
type Event struct {
	// Action is one of the Action constants.
	Action string
	// Purpose and Version identify the key; both are empty for canary
	// actions.
	Purpose Purpose
	Version uint32
	// WrapperID is the ID of the wrapper the key or canary is wrapped by
	// after the change.
	WrapperID string
	// Time is when the change was made, from the configured clock.
	Time time.Time
}
