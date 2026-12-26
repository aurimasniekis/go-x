package storage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

var (
	// ErrUnknownCategory is returned by [Storage.Cleanup] and
	// [Storage.CleanupBefore] for an ID that no category has. It comes with
	// the apperr code CodeNotFound.
	ErrUnknownCategory = errors.New("storage: unknown category")
	// ErrTooRecent is returned by [Storage.Cleanup] and
	// [Storage.CleanupBefore] for an age of zero or less, or below the
	// category's MinAge. It comes with the apperr code CodeInvalid.
	ErrTooRecent = errors.New("storage: cutoff too recent")
	// ErrInvalidOption is returned by [New] for an invalid argument, option,
	// category or source, and by a built-in source that New has not bound.
	// It comes with the apperr code CodeInvalid.
	ErrInvalidOption = errors.New("storage: invalid option")
)

// Usage is how much a category holds.
type Usage struct {
	// Count is the number of rows or files.
	Count int64
	// Bytes is the size of their content, an estimate (see the package
	// documentation).
	Bytes int64
	// Oldest is the time of the oldest one, in UTC for the built-in sources.
	// It is the zero time when there is none, or none with a time.
	Oldest time.Time
}

// Result is what a cleanup removed or, for a dry run, would remove.
type Result struct {
	// Count is the number of rows or files.
	Count int64
	// Bytes is the size of their content, an estimate.
	Bytes int64
	// Before is the cutoff: only what is older was considered. Pass it to
	// [Storage.CleanupBefore] to confirm a dry run.
	Before time.Time
	// DryRun is true when nothing was removed.
	DryRun bool
}

// Source is the data of one category. [Table], [FileSource] and
// [PrunedSource] implement it once [New] has bound them; write your own for
// data with its own deletion rules, such as a module with a Purge method.
//
// A Source used by a [Storage] must be safe for concurrent use.
type Source interface {
	// Usage reports how much the category holds.
	Usage(ctx context.Context) (Usage, error)
	// Cleanup removes what is older than before, or with dryRun only counts
	// it. A dry run and a cleanup with the same before should agree. When it
	// fails midway it returns what it had removed along with the error.
	Cleanup(ctx context.Context, before time.Time, dryRun bool) (Result, error)
}

// Category is one kind of data a [Storage] reports and cleans up.
type Category struct {
	// ID identifies the category; it is required and unique in a Storage.
	ID string
	// Title is the name shown to people.
	Title string
	// MinAge is the youngest data a cleanup may remove. Zero sets no minimum
	// beyond the age having to be positive; negative is invalid.
	MinAge time.Duration
	// Source holds the data. It is required.
	Source Source
}

// CategoryUsage is one [Category] and its [Usage], as [Storage.List] returns
// it.
type CategoryUsage struct {
	ID     string
	Title  string
	MinAge time.Duration
	Usage
}

// Option configures [New].
type Option func(*config)

type config struct {
	now func() time.Time
}

// WithClock sets the clock that cutoffs and ages are measured against. The
// default is [time.Now]; nil is invalid.
func WithClock(now func() time.Time) Option {
	return func(c *config) { c.now = now }
}

// Storage reports and cleans up a fixed set of categories. Create it with
// [New]; the zero value is not usable. It is safe for concurrent use,
// provided its custom sources and Pruners are.
type Storage struct {
	now        func() time.Time
	categories []Category
}

// New returns a Storage over the categories, in the given order. It binds
// every [Table] and [PrunedSource] to db, and every [FileSource] to dir;
// other sources are used as they are. db may be nil and dir empty when no
// source needs them. New does not touch the database or the directory, so a
// missing table or column is reported by the first call that reads it.
//
// New returns an error wrapping [ErrInvalidOption] for a nil clock, an empty
// or repeated category ID, a negative MinAge, a nil Source, a source that
// needs a missing db or dir, and an invalid [Table], [FileSource] or
// [PrunedSource].
func New(db *sqlitedb.DB, dir string, categories []Category, opts ...Option) (*Storage, error) {
	cfg := config{now: time.Now}
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	if cfg.now == nil {
		return nil, invalid("nil clock")
	}
	s := &Storage{now: cfg.now, categories: slices.Clone(categories)}
	seen := make(map[string]bool, len(categories))
	for i := range s.categories {
		c := &s.categories[i]
		switch {
		case c.ID == "":
			return nil, invalid("category without an ID")
		case seen[c.ID]:
			return nil, invalid("category %q is listed twice", c.ID)
		case c.MinAge < 0:
			return nil, invalid("category %q has a negative MinAge", c.ID)
		case c.Source == nil:
			return nil, invalid("category %q has no source", c.ID)
		}
		seen[c.ID] = true
		src, err := bind(db, dir, c.Source)
		if err != nil {
			return nil, fmt.Errorf("storage: category %q: %w", c.ID, err)
		}
		c.Source = src
	}
	return s, nil
}

// bind turns a declarative source into one over db or dir.
func bind(db *sqlitedb.DB, dir string, src Source) (Source, error) {
	switch v := src.(type) {
	case Table:
		return bindTable(db, v)
	case *Table:
		if v == nil {
			return nil, invalid("nil source")
		}
		return bindTable(db, *v)
	case FileSource:
		return bindFiles(db, dir, v)
	case *FileSource:
		if v == nil {
			return nil, invalid("nil source")
		}
		return bindFiles(db, dir, *v)
	case PrunedSource:
		return bindPruned(db, v)
	case *PrunedSource:
		if v == nil {
			return nil, invalid("nil source")
		}
		return bindPruned(db, *v)
	default:
		return src, nil
	}
}

// List returns every category with its usage, in the order given to [New].
// It reads all the data of every category, so do not call it on every
// request. It returns the first error of a source, wrapped.
func (s *Storage) List(ctx context.Context) ([]CategoryUsage, error) {
	out := make([]CategoryUsage, 0, len(s.categories))
	for _, c := range s.categories {
		u, err := c.Source.Usage(ctx)
		if err != nil {
			return nil, fmt.Errorf("storage: usage of %q: %w", c.ID, err)
		}
		out = append(out, CategoryUsage{ID: c.ID, Title: c.Title, MinAge: c.MinAge, Usage: u})
	}
	return out, nil
}

// Cleanup removes the data of the category id that is older than olderThan,
// or with dryRun only counts it. The cutoff, now minus olderThan rounded down
// to a millisecond, is in Result.Before.
//
// It returns an error wrapping [ErrUnknownCategory] for an unknown id,
// [ErrTooRecent] when olderThan is zero, negative or below the category's
// MinAge, and the source's error wrapped. With a source error the Result
// holds what was removed before the failure.
func (s *Storage) Cleanup(ctx context.Context, id string, olderThan time.Duration, dryRun bool) (Result, error) {
	c, err := s.category(id)
	if err != nil {
		return Result{}, err
	}
	if err := checkAge(c, olderThan); err != nil {
		return Result{}, err
	}
	return run(ctx, c, s.now().Add(-olderThan), dryRun)
}

// CleanupBefore is [Storage.Cleanup] with the cutoff given as a time. Pass it
// the Before of a dry run to remove what that run showed, however much later
// the confirmation comes. The cutoff is rounded down to a millisecond.
//
// It returns an error wrapping [ErrTooRecent] when before is not in the past,
// or its age is below the category's MinAge, and otherwise errors as
// [Storage.Cleanup] does.
func (s *Storage) CleanupBefore(ctx context.Context, id string, before time.Time, dryRun bool) (Result, error) {
	c, err := s.category(id)
	if err != nil {
		return Result{}, err
	}
	if err := checkAge(c, s.now().Sub(before)); err != nil {
		return Result{}, err
	}
	return run(ctx, c, before, dryRun)
}

func (s *Storage) category(id string) (Category, error) {
	for _, c := range s.categories {
		if c.ID == id {
			return c, nil
		}
	}
	return Category{}, apperr.Wrap(apperr.CodeNotFound, ErrUnknownCategory, "unknown storage category %q", id)
}

func checkAge(c Category, age time.Duration) error {
	if age <= 0 || age < c.MinAge {
		return apperr.Wrap(apperr.CodeInvalid, ErrTooRecent,
			"the age must be positive and at least %s for category %q", c.MinAge, c.ID)
	}
	return nil
}

func run(ctx context.Context, c Category, before time.Time, dryRun bool) (Result, error) {
	before = before.Truncate(time.Millisecond)
	res, err := c.Source.Cleanup(ctx, before, dryRun)
	res.Before, res.DryRun = before, dryRun
	if err != nil {
		return res, fmt.Errorf("storage: cleanup of %q: %w", c.ID, err)
	}
	return res, nil
}

// invalid returns an error wrapping [ErrInvalidOption].
func invalid(format string, args ...any) error {
	return apperr.Wrap(apperr.CodeInvalid, ErrInvalidOption, format, args...)
}

// unbound is the error of a built-in source used without [New].
func unbound() error {
	return invalid("the source is not bound to a database or directory: pass it to New in a Category")
}
