package ca

import (
	"context"
	"crypto"
	"crypto/x509"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/audit"
)

// Option configures a [Manager].
type Option func(*Manager) error

// Defaults of the Manager options.
const (
	DefaultLeafLifetime = 24 * time.Hour
	DefaultCacheSize    = 4096
	DefaultMinAnnounce  = time.Minute
	DefaultIssueTimeout = 30 * time.Second
	DefaultIssueLimit   = 64
	DefaultMaxStateAge  = 24 * time.Hour
)

// WithClock sets the source of the current time. The default is time.Now. A
// nil now is [ErrInvalidOption].
func WithClock(now func() time.Time) Option {
	return func(m *Manager) error {
		if now == nil {
			return fmt.Errorf("%w: nil clock", ErrInvalidOption)
		}
		m.now = now
		return nil
	}
}

// WithRecorder records lifecycle changes and issued certificates. Without a
// Recorder (the default, and with a nil one) nothing is recorded.
//
// The events ca.create, ca.adopt, ca.request, ca.issuer.renew, ca.announce,
// ca.activate, ca.retire and ca.revoke are required: when recording fails,
// the change does not happen. They are written before the document is saved;
// if the save then fails, a second event with outcome failure follows. A
// process that dies in between leaves a record of a change that did not
// happen, never a change without a record.
//
// ca.certificate.issue is best effort and counted when lost (see
// [Manager.LostAuditEvents]), or required with [WithStrictAudit].
func WithRecorder(r *audit.Recorder) Option {
	return func(m *Manager) error {
		m.rec = r
		return nil
	}
}

// WithStrictAudit makes an issued certificate depend on its audit record: if
// ca.certificate.issue cannot be recorded, no certificate is returned. The
// default is to count the loss.
func WithStrictAudit() Option {
	return func(m *Manager) error {
		m.strict = true
		return nil
	}
}

// WithDomain maps the tenant passed to [Manager.Certificate] to a domain. The
// default is the tenant itself, and "default" for "". Other methods take
// domain names as they are. A nil domain is [ErrInvalidOption]; domain must
// be safe for concurrent use.
func WithDomain(domain func(tenant string) string) Option {
	return func(m *Manager) error {
		if domain == nil {
			return fmt.Errorf("%w: nil domain function", ErrInvalidOption)
		}
		m.domainFor = domain
		return nil
	}
}

// WithLeafLifetime sets how long leaves are valid, from one minute up. The
// default is [DefaultLeafLifetime]; NotBefore is five minutes before the
// issue. Cached leaves are renewed at half their remaining life. Give every
// Manager that shares a store the same value: [Manager.Retire] waits for the
// longest lifetime it knows of.
func WithLeafLifetime(d time.Duration) Option {
	return func(m *Manager) error {
		if d < time.Minute {
			return fmt.Errorf("%w: leaf lifetime below one minute", ErrInvalidOption)
		}
		m.leafLife = d
		return nil
	}
}

// WithCacheSize bounds the number of leaves [Manager.Certificate] keeps; the
// least recently used one is dropped. The default is [DefaultCacheSize]. A
// size below one is [ErrInvalidOption].
func WithCacheSize(n int) Option {
	return func(m *Manager) error {
		if n < 1 {
			return fmt.Errorf("%w: cache size below one", ErrInvalidOption)
		}
		m.cacheSize = n
		return nil
	}
}

// WithIssueLimit bounds the issues in progress, of [Manager.Certificate] and
// [Manager.Issue] together. Above it, a caller waits under its own context.
// A quarter of the limit, at least one, is reserved for hosts that
// [Manager.Certificate] has a cached leaf for, so that requests for new names
// cannot keep their renewals waiting; the rest is for everything else, and for
// renewals when free. A limit of one cannot be split. The default is
// [DefaultIssueLimit]; below one is [ErrInvalidOption].
func WithIssueLimit(n int) Option {
	return func(m *Manager) error {
		if n < 1 {
			return fmt.Errorf("%w: issue limit below one", ErrInvalidOption)
		}
		m.limit(n)
		return nil
	}
}

// WithMaxStateAge sets how long a loaded domain is used without a successful
// read of the store. After it, the Manager reads again before it answers, and
// refuses with [ErrStale] if it cannot: a process cut off from the store does
// not go on signing for a generation that may have been revoked. The default,
// [DefaultMaxStateAge], rides out a store outage of a day and equals the
// default leaf lifetime; with [Manager.Maintain] running hourly it is only
// reached when that has failed all day. Make it shorter where a revocation
// has to reach a cut-off process sooner. Zero removes the limit; a negative
// value is [ErrInvalidOption].
func WithMaxStateAge(d time.Duration) Option {
	return func(m *Manager) error {
		if d < 0 {
			return fmt.Errorf("%w: negative state age", ErrInvalidOption)
		}
		m.maxAge = d
		return nil
	}
}

// WithIssueTimeout bounds one issue by [Manager.Certificate] or
// [Manager.Issue], from the moment it may start (see [WithIssueLimit]). The default is [DefaultIssueTimeout].
// A Signer has to honor its context for the bound to hold.
func WithIssueTimeout(d time.Duration) Option {
	return func(m *Manager) error {
		if d <= 0 {
			return fmt.Errorf("%w: issue timeout not positive", ErrInvalidOption)
		}
		m.issueTimeout = d
		return nil
	}
}

// WithMinAnnounce sets how long a generation must have been announced before
// it can be activated, so that other processes have reloaded and clients have
// the new bundle. The default is [DefaultMinAnnounce]; make it longer than
// the reload interval. Zero removes the wait; a negative value is
// [ErrInvalidOption].
func WithMinAnnounce(d time.Duration) Option {
	return func(m *Manager) error {
		if d < 0 {
			return fmt.Errorf("%w: negative announce time", ErrInvalidOption)
		}
		m.minAnnounce = d
		return nil
	}
}

// WithActivateCheck lets the application hold back [Manager.Activate]: an
// error from check refuses it with [ErrNotConfirmed]. There is none by
// default. check is called without any lock held and may read the Manager.
func WithActivateCheck(check func(ctx context.Context, domain string, number int64) error) Option {
	return func(m *Manager) error {
		m.activateCheck = check
		return nil
	}
}

// WithRetireCheck answers whether a generation may leave the bundle when a
// cross certificate is in use: nil from check confirms that no client which
// read its trust store before announced still runs; announced is when the
// generation that replaced number was added. Without a check (the default),
// such a generation is never retired. check is called by [Manager.Retire]
// and [Manager.Maintain], without any lock held.
func WithRetireCheck(check func(ctx context.Context, domain string, number int64, announced time.Time) error) Option {
	return func(m *Manager) error {
		m.retireCheck = check
		return nil
	}
}

// WithExternalKeys supplies the key or Signer of an adopted issuer to a
// process that did not adopt it. Private keys that can be exported (ECDSA,
// RSA, Ed25519) are sealed into the store and need no such function; a KMS or
// HSM key and a Signer cannot be stored. keys returns exactly one of the two
// for the issuer certificate given. It is called when a certificate is first
// issued after a load, and must be safe for concurrent use.
func WithExternalKeys(keys func(ctx context.Context, domain string, issuer *x509.Certificate) (crypto.Signer, Signer, error)) Option {
	return func(m *Manager) error {
		m.externalKeys = keys
		return nil
	}
}
