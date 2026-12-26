package settings

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Sealer seals and opens secrets with additional data that binds each sealed
// value to its row. keyring.Sealer implements it. Implementations must be safe
// for concurrent use, and their errors must not contain the plaintext.
type Sealer interface {
	// Seal encrypts plaintext, binding it to aad.
	Seal(aad, plaintext []byte) ([]byte, error)
	// Open decrypts a value made by Seal with the same aad.
	Open(aad, sealed []byte) ([]byte, error)
}

// Option configures [Define], [MustDefine], [Install], [Verify] and
// [SchemaFor]. Options that do not apply to a function (secrets and the clock
// for [Install]) are accepted and ignored, so one option list can be shared.
type Option func(*config) error

type config struct {
	tables  Tables
	sealer  Sealer
	secrets []string
	now     func() time.Time
}

// nameRE matches section and secret names. It excludes "/", which joins the
// two into a secret's ID.
var nameRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// Secrets declares the secrets of a section, sealed with s. A name is 1 to 64
// letters, digits, "_", "." or "-", not starting with "." or "-". It may be
// given once per section. A nil s, no names, a repeated or invalid name, or a
// second Secrets option make [Define] return an error wrapping
// [ErrInvalidOption].
//
// Use one keyring purpose per table set (the tables of one [WithTables]): the
// same for every section stored in it, and a different one for every other
// table set. Resealing after a key rotation reads a whole table under one
// purpose, and the separate purpose stops a sealed value moved between table
// sets from opening, which the additional data alone does not (it does not
// name the table).
func Secrets(s Sealer, names ...string) Option {
	return func(c *config) error {
		if s == nil || len(names) == 0 {
			return fmt.Errorf("%w: secrets need a sealer and at least one name", ErrInvalidOption)
		}
		if c.sealer != nil {
			return fmt.Errorf("%w: secrets are declared twice", ErrInvalidOption)
		}
		seen := map[string]bool{}
		for _, n := range names {
			if !nameRE.MatchString(n) {
				return fmt.Errorf("%w: secret name %q", ErrInvalidOption, n)
			}
			if seen[strings.ToLower(n)] {
				return fmt.Errorf("%w: secret %q is declared twice", ErrInvalidOption, n)
			}
			seen[strings.ToLower(n)] = true
		}
		c.sealer, c.secrets = s, append([]string(nil), names...)
		return nil
	}
}

// WithTables sets the table names; empty fields keep the defaults. Give the
// same option to every call that touches the tables. Names must be plain
// identifiers (letters, digits and underscores, not starting with a digit) of
// at most 64 bytes, and differ; otherwise the function returns an error
// wrapping [ErrInvalidOption].
func WithTables(t Tables) Option {
	return func(c *config) error {
		if t.Sections != "" {
			c.tables.Sections = t.Sections
		}
		if t.Secrets != "" {
			c.tables.Secrets = t.Secrets
		}
		return nil
	}
}

// WithClock sets the clock of the updated_at columns; the default is
// [time.Now]. A nil now makes [Define] return an error wrapping
// [ErrInvalidOption].
func WithClock(now func() time.Time) Option {
	return func(c *config) error {
		if now == nil {
			return fmt.Errorf("%w: clock must not be nil", ErrInvalidOption)
		}
		c.now = now
		return nil
	}
}

func newConfig(opts []Option) (config, error) {
	c := config{tables: DefaultTables(), now: time.Now}
	for _, o := range opts {
		if o == nil {
			continue
		}
		if err := o(&c); err != nil {
			return c, err
		}
	}
	return c, c.tables.check()
}
