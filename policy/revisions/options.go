package revisions

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// DefaultMaxContentSize is the largest document [Store.Append] accepts unless
// [WithMaxContentSize] says otherwise: 1 MiB.
const DefaultMaxContentSize = 1 << 20

// Option configures [New], [Install], [Verify] and [SchemaFor]. Options that
// do not apply to a function (the clock and size limit for [Install]) are
// accepted and ignored, so one option list can be shared.
type Option func(*config) error

type config struct {
	tables       Tables
	maxSize      int
	maxFollowers int
	maxFollowed  int
	now          func() time.Time
}

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// WithTables sets the table names; empty fields keep the defaults. Give the
// same option to every call that touches the tables. Names must be plain
// identifiers (letters, digits and underscores, not starting with a digit) of
// at most 64 bytes, and differ; otherwise the function returns an error
// wrapping [ErrInvalidOption].
func WithTables(t Tables) Option {
	return func(c *config) error {
		if t.Revisions != "" {
			c.tables.Revisions = t.Revisions
		}
		if t.Heads != "" {
			c.tables.Heads = t.Heads
		}
		if t.Followers != "" {
			c.tables.Followers = t.Followers
		}
		return nil
	}
}

// WithMaxContentSize sets the largest document, in bytes, that [Store.Append]
// accepts; the default is [DefaultMaxContentSize]. It does not affect
// revisions that are already stored. A size that is not positive is an error
// wrapping [ErrInvalidOption].
func WithMaxContentSize(bytes int) Option {
	return func(c *config) error {
		if bytes <= 0 {
			return fmt.Errorf("%w: max content size must be positive", ErrInvalidOption)
		}
		c.maxSize = bytes
		return nil
	}
}

// WithClock sets the clock of CreatedAt and ActivatedAt; the default is
// [time.Now]. A nil now is an error wrapping [ErrInvalidOption].
func WithClock(now func() time.Time) Option {
	return func(c *config) error {
		if now == nil {
			return fmt.Errorf("%w: clock must not be nil", ErrInvalidOption)
		}
		c.now = now
		return nil
	}
}

// WithMaxFollowers sets how many followers of one name [Store.Report] keeps;
// the default is [DefaultMaxFollowers]. Followers already stored stay. A
// number that is not positive is an error wrapping [ErrInvalidOption].
func WithMaxFollowers(n int) Option {
	return func(c *config) error {
		if n <= 0 {
			return fmt.Errorf("%w: max followers must be positive", ErrInvalidOption)
		}
		c.maxFollowers = n
		return nil
	}
}

// WithMaxFollowedNames sets how many names one follower ID can report for; the
// default is [DefaultMaxFollowedNames]. Rows already stored stay. A number that
// is not positive is an error wrapping [ErrInvalidOption].
func WithMaxFollowedNames(n int) Option {
	return func(c *config) error {
		if n <= 0 {
			return fmt.Errorf("%w: max followed names must be positive", ErrInvalidOption)
		}
		c.maxFollowed = n
		return nil
	}
}

func newConfig(opts []Option) (config, error) {
	c := config{
		tables:  Tables{Revisions: DefaultRevisionsTable, Heads: DefaultHeadsTable, Followers: DefaultFollowersTable},
		maxSize: DefaultMaxContentSize, maxFollowers: DefaultMaxFollowers, maxFollowed: DefaultMaxFollowedNames,
		now: time.Now,
	}
	for _, o := range opts {
		if o == nil {
			continue
		}
		if err := o(&c); err != nil {
			return c, err
		}
	}
	for _, n := range []string{c.tables.Revisions, c.tables.Heads, c.tables.Followers} {
		if !identRE.MatchString(n) {
			return c, fmt.Errorf("%w: table name %q is not a plain identifier", ErrInvalidOption, n)
		}
	}
	if strings.EqualFold(c.tables.Revisions, c.tables.Heads) {
		return c, fmt.Errorf("%w: both tables are named %q", ErrInvalidOption, c.tables.Heads)
	}
	for _, n := range []string{c.tables.Revisions, c.tables.Heads} {
		if strings.EqualFold(n, c.tables.Followers) {
			return c, fmt.Errorf("%w: both tables are named %q", ErrInvalidOption, n)
		}
	}
	return c, nil
}
