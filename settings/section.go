package settings

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/redact"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// aadDomain is the first part of the additional data of every sealed secret.
const aadDomain = "settings"

// Querier is the part of *sql.DB, *sql.Tx, *sql.Conn and sqlitedb.Tx that a
// [Section] needs. A Section never begins, commits or rolls back.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Result describes a successful [Section.Put]. It holds names only, never
// values, so it can go into an audit event as it is.
type Result struct {
	// Version is the new version of the section.
	Version Version
	// Changed are the sorted names of the top-level JSON fields and secrets
	// that this write changed, including stored fields that T does not have and
	// that the write therefore dropped (top-level fields only). A write over a
	// stored value that is not a JSON object lists every field. A replaced secret is listed even when the new
	// value equals the old one, a cleared one only when it was set. It is
	// empty when nothing changed, although the version still rose.
	Changed []string
}

// Section is one named group of settings with values of type T. Create it with
// [Define]; the zero value is not usable. It is safe for concurrent use.
type Section[T any] struct {
	name     string
	cfg      config
	validate func(T) error
	fields   []field
	defaults map[string]json.RawMessage
}

// Define declares the section name with values of the struct type T.
//
// defaults are copied when Define is called; they are what [Section.Get]
// returns for fields nothing is stored for, so a field added to T later gets
// its default. Only what encoding/json encodes is kept: unexported fields and
// fields tagged "-" are always zero. The defaults are not validated, so they
// may leave out what a user has to fill in.
//
// validate, which may be nil, checks the values of every [Section.Put]; its
// message must not quote values that are confidential. It must be safe for
// concurrent use.
//
// Every value in T must survive being encoded and decoded by encoding/json.
// Types with a lossy encoding are not supported; Define detects only those
// listed below.
//
// Define returns an error wrapping [ErrInvalidOption] for an invalid name (the
// rules of [Secrets]) or option, and for a T that is not a struct, encodes
// itself (MarshalJSON, MarshalText or their counterparts), uses the embed,
// inline or unknown JSON options, an embedded struct pointer, an unexported
// embedded struct with a JSON name or a JSON name with characters such as
// quotes and backslashes, holds at any depth a type of the redact package or a
// [SecretChange] (declare the secret with [Secrets] instead), has a JSON field
// at any depth named like a secret (ignoring case; map keys and the contents
// of interface values cannot be checked), or whose defaults cannot be
// encoded.
func Define[T any](name string, defaults T, validate func(T) error, opts ...Option) (*Section[T], error) {
	if !nameRE.MatchString(name) {
		return nil, fmt.Errorf("%w: section name %q", ErrInvalidOption, name)
	}
	fail := func(err error) (*Section[T], error) {
		return nil, fmt.Errorf("settings: define %q: %w", name, err)
	}
	cfg, err := newConfig(opts)
	if err != nil {
		return fail(err)
	}
	t := reflect.TypeFor[T]()
	if t.Kind() != reflect.Struct || customCodec(t) {
		return fail(fmt.Errorf("%w: the type must be a struct without its own JSON or text encoding", ErrInvalidOption))
	}
	if lossy(t, map[reflect.Type]bool{}) {
		return fail(fmt.Errorf("%w: redact types and SecretChange do not survive encoding; declare a secret with Secrets",
			ErrInvalidOption))
	}
	fields, err := typeFields(t)
	if err != nil {
		return fail(err)
	}
	if found := secretField(t, cfg.secrets, map[reflect.Type]bool{}); found != "" {
		return fail(fmt.Errorf("%w: JSON field %q has the name of a secret", ErrInvalidOption, found))
	}
	s := &Section[T]{name: name, cfg: cfg, validate: validate, fields: fields}
	if s.defaults, err = s.encode(defaults); err != nil {
		return fail(fmt.Errorf("%w: the defaults cannot be encoded", ErrInvalidOption))
	}
	if _, err = s.decode(s.defaults); err != nil {
		return fail(fmt.Errorf("%w: the defaults cannot be decoded", ErrInvalidOption))
	}
	return s, nil
}

// MustDefine is [Define] for package-level declarations: it panics when Define
// returns an error, which is a programmer error.
func MustDefine[T any](name string, defaults T, validate func(T) error, opts ...Option) *Section[T] {
	s, err := Define(name, defaults, validate, opts...)
	if err != nil {
		panic(err)
	}
	return s
}

// Get returns the values of the section and their version. Stored top-level
// fields are laid over the defaults and the result is decoded into a new T, so
// a stored map or nested struct replaces its default as a whole. When nothing
// is stored it returns the defaults and version 0.
//
// A stored value that is not a JSON object, or no longer decodes into T,
// returns an error wrapping [ErrInvalid] together with the stored version,
// with which [Section.Put] can overwrite it. Database errors are wrapped.
func (s *Section[T]) Get(ctx context.Context, q Querier) (T, Version, error) {
	var zero T
	stored, version, corrupt, err := s.load(ctx, q)
	if err != nil {
		return zero, 0, err
	}
	if corrupt {
		return zero, version, apperr.Wrap(apperr.CodeInternal, ErrInvalid,
			"settings: section %q: the stored value is not a JSON object", s.name)
	}
	v, err := s.decode(s.overlay(stored))
	if err != nil {
		return zero, version, apperr.Wrap(apperr.CodeInternal, err, "settings: section %q", s.name)
	}
	return v, version, nil
}

// Put stores values and applies the secret changes, if ifVersion is the stored
// version (0 while nothing is stored). Secrets absent from the map are kept.
// values replace the stored ones as a whole: a stored field that T does not
// have, for example one written by a newer version of the application, is
// dropped and listed in [Result.Changed]. Every successful Put raises the
// version by one, also when only secrets or nothing changed.
//
// q must be a transaction (a sqlitedb.Tx or *sql.Tx), so that values and
// secrets change together; after an error, roll it back. A *sql.DB is refused.
// Put does not keep q and may be repeated, so it works inside sqlitedb.DB.Tx.
//
// It returns errors wrapping [ErrInvalidOption] for a *sql.DB,
// [ErrUnknownSecret] for a change of an undeclared secret, [ErrInvalid] when
// a secret is replaced with redact.Redacted or values cannot be encoded or the
// validator refuses them (the validator's
// error is wrapped too, and the Fields of an apperr error are kept), and
// [ErrVersion] when the version does not match. Errors of the [Sealer] and the
// database are wrapped.
func (s *Section[T]) Put(ctx context.Context, q Querier, values T, secrets map[string]SecretChange, ifVersion Version) (Result, error) {
	if _, ok := q.(*sql.DB); ok {
		return Result{}, fmt.Errorf("settings: put %q: %w: a *sql.DB is not a transaction", s.name, ErrInvalidOption)
	}
	names := slices.Sorted(maps.Keys(secrets))
	for _, n := range names {
		if !slices.Contains(s.cfg.secrets, n) {
			// The name is not echoed: it comes from the client and could be anything.
			return Result{}, apperr.Wrap(apperr.CodeInvalid, ErrUnknownSecret, "settings: section %q", s.name)
		}
		if c := secrets[n]; c.op == replaceSecret && c.value.Reveal() == redact.Redacted {
			return Result{}, apperr.Wrap(apperr.CodeInvalid, ErrInvalid,
				"settings: section %q: secret %q: the redaction placeholder is not a value", s.name, n)
		}
	}
	next, err := s.check(values)
	if err != nil {
		return Result{}, err
	}
	value, err := json.Marshal(next)
	if err != nil {
		return Result{}, s.encodeError()
	}
	sealed, err := s.seal(secrets)
	if err != nil {
		return Result{}, err
	}

	stored, version, corrupt, err := s.load(ctx, q)
	if err != nil {
		return Result{}, err
	}
	if version != ifVersion {
		return Result{}, s.versionError()
	}
	if err := s.write(ctx, q, string(value), ifVersion); err != nil {
		return Result{}, err
	}

	old := s.overlay(stored)
	var changed []string
	for _, f := range s.fields {
		// Nothing is known about a corrupt value, so every field counts.
		if corrupt || !bytes.Equal(old[f.name], next[f.name]) {
			changed = append(changed, f.name)
		}
	}
	for name := range stored {
		if !s.hasField(name) {
			changed = append(changed, name)
		}
	}
	for _, n := range names {
		done, err := s.applySecret(ctx, q, n, secrets[n].op, sealed[n])
		if err != nil {
			return Result{}, fmt.Errorf("settings: put %q: secret %q: %w", s.name, n, err)
		}
		if done {
			changed = append(changed, n)
		}
	}
	slices.Sort(changed)
	return Result{Version: ifVersion + 1, Changed: slices.Compact(changed)}, nil
}

// Secret opens the secret name. It returns errors wrapping [ErrUnknownSecret]
// for an undeclared name, [ErrSecretNotSet] when no value is stored and
// [ErrSecretUnreadable] (and the Sealer's error) when it cannot be opened.
func (s *Section[T]) Secret(ctx context.Context, q Querier, name string) (redact.Secret[string], error) {
	var none redact.Secret[string]
	if !slices.Contains(s.cfg.secrets, name) {
		return none, apperr.Wrap(apperr.CodeInvalid, ErrUnknownSecret, "settings: section %q", s.name)
	}
	id := s.secretID(name)
	var sealed []byte
	err := q.QueryRowContext(ctx, "SELECT sealed FROM "+s.cfg.tables.Secrets+" WHERE id = ?", id).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return none, apperr.Wrap(apperr.CodeNotFound, ErrSecretNotSet, "settings: section %q: secret %q", s.name, name)
	}
	if err != nil {
		return none, fmt.Errorf("settings: section %q: secret %q: %w", s.name, name, err)
	}
	plain, err := s.cfg.sealer.Open(keyring.AAD(aadDomain, id), sealed)
	if err != nil {
		return none, apperr.Wrap(apperr.CodeInternal, fmt.Errorf("%w: %w", ErrSecretUnreadable, err),
			"settings: section %q: secret %q", s.name, name)
	}
	return redact.NewSecret(string(plain)), nil
}

// SecretsSet reports for every declared secret whether a value is stored,
// without opening any. Database errors are wrapped.
func (s *Section[T]) SecretsSet(ctx context.Context, q Querier) (map[string]bool, error) {
	set := make(map[string]bool, len(s.cfg.secrets))
	for _, n := range s.cfg.secrets {
		set[n] = false
	}
	if len(set) == 0 {
		return set, nil
	}
	fail := func(err error) (map[string]bool, error) {
		return nil, fmt.Errorf("settings: section %q: secrets: %w", s.name, err)
	}
	rows, err := q.QueryContext(ctx, "SELECT name FROM "+s.cfg.tables.Secrets+" WHERE section = ?", s.name)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return fail(err)
		}
		if _, ok := set[n]; ok {
			set[n] = true
		}
	}
	if err := rows.Err(); err != nil {
		return fail(err)
	}
	return set, nil
}

func (s *Section[T]) secretID(name string) string { return s.name + "/" + name }

func (s *Section[T]) hasField(name string) bool {
	return slices.ContainsFunc(s.fields, func(f field) bool { return f.name == name })
}

// encode returns values as their top-level JSON members. Omitted members are
// filled with null, so that a value set to zero still overrides its default.
// A member that is not one of s.fields is an error: it would be stored and
// never read back.
func (s *Section[T]) encode(values T) (map[string]json.RawMessage, error) {
	b, err := json.Marshal(&values)
	if err != nil {
		return nil, err //nolint:wrapcheck // replaced by a message without values
	}
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err //nolint:wrapcheck // replaced by a message without values
	}
	for name := range m {
		if !s.hasField(name) {
			return nil, fmt.Errorf("%w: unexpected member %q", ErrInvalid, name)
		}
	}
	for _, f := range s.fields {
		if _, ok := m[f.name]; !ok && f.omittable {
			m[f.name] = json.RawMessage("null")
		}
	}
	return m, nil
}

// overlay returns the defaults with the stored members of known fields laid
// over them.
func (s *Section[T]) overlay(stored map[string]json.RawMessage) map[string]json.RawMessage {
	m := maps.Clone(s.defaults)
	for _, f := range s.fields {
		if v, ok := stored[f.name]; ok {
			m[f.name] = v
		}
	}
	return m
}

// decode decodes m into a new T. Its errors name a field at most, never a
// value.
func (s *Section[T]) decode(m map[string]json.RawMessage) (T, error) {
	var v T
	b, err := json.Marshal(m)
	if err == nil {
		err = json.Unmarshal(b, &v)
	}
	if err == nil {
		return v, nil
	}
	var zero T
	if te, ok := errors.AsType[*json.UnmarshalTypeError](err); ok && te.Field != "" {
		for _, f := range s.fields {
			if te.Field == f.name {
				return zero, fmt.Errorf("%w: field %q cannot be decoded", ErrInvalid, f.name)
			}
		}
	}
	return zero, fmt.Errorf("%w: the values cannot be decoded", ErrInvalid)
}

// check encodes values and validates what a later Get would return.
func (s *Section[T]) check(values T) (map[string]json.RawMessage, error) {
	next, err := s.encode(values)
	if err != nil {
		return nil, s.encodeError()
	}
	v, err := s.decode(next)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInvalid, err, "settings: section %q", s.name)
	}
	if s.validate == nil {
		return next, nil
	}
	if err := s.validate(v); err != nil {
		out := apperr.Wrap(apperr.CodeInvalid, fmt.Errorf("%w: %w", ErrInvalid, err), "settings: section %q", s.name)
		if ae, ok := errors.AsType[*apperr.Error](err); ok {
			out.Fields = ae.Fields
		}
		return nil, out
	}
	return next, nil
}

func (s *Section[T]) encodeError() error {
	return apperr.Wrap(apperr.CodeInvalid, ErrInvalid, "settings: section %q: the values cannot be encoded", s.name)
}

func (s *Section[T]) versionError() error {
	return apperr.Wrap(apperr.CodePrecondition, ErrVersion, "settings: section %q changed since it was read", s.name)
}

// load returns the stored members and version, both zero without a row.
// corrupt reports a stored value that is not a JSON object; it has no members.
func (s *Section[T]) load(ctx context.Context, q Querier) (map[string]json.RawMessage, Version, bool, error) {
	var value string
	var version Version
	err := q.QueryRowContext(ctx, "SELECT value, version FROM "+s.cfg.tables.Sections+" WHERE name = ?", s.name).
		Scan(&value, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, fmt.Errorf("settings: section %q: read: %w", s.name, err)
	}
	var m map[string]json.RawMessage
	corrupt := json.Unmarshal([]byte(value), &m) != nil || m == nil
	if corrupt {
		m = nil
	}
	return m, version, corrupt, nil
}

// write stores value as version ifVersion+1, only if the row is still at
// ifVersion.
func (s *Section[T]) write(ctx context.Context, q Querier, value string, ifVersion Version) error {
	now := sqlitedb.Millis(s.cfg.now())
	var res sql.Result
	var err error
	if ifVersion == 0 {
		res, err = q.ExecContext(ctx, "INSERT INTO "+s.cfg.tables.Sections+
			" (name, value, version, updated_at) VALUES (?, ?, 1, ?) ON CONFLICT (name) DO NOTHING", s.name, value, now)
	} else {
		res, err = q.ExecContext(ctx, "UPDATE "+s.cfg.tables.Sections+
			" SET value = ?, version = version + 1, updated_at = ? WHERE name = ? AND version = ?", value, now, s.name, int64(ifVersion))
	}
	if err != nil {
		return fmt.Errorf("settings: put %q: %w", s.name, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("settings: put %q: %w", s.name, err)
	}
	if n == 0 {
		return s.versionError()
	}
	return nil
}

// seal seals the replaced secrets before anything is written.
func (s *Section[T]) seal(secrets map[string]SecretChange) (map[string][]byte, error) {
	sealed := map[string][]byte{}
	for n, c := range secrets {
		if c.op != replaceSecret {
			continue
		}
		b, err := s.cfg.sealer.Seal(keyring.AAD(aadDomain, s.secretID(n)), []byte(c.value.Reveal()))
		if err != nil {
			return nil, fmt.Errorf("settings: put %q: seal secret %q: %w", s.name, n, err)
		}
		sealed[n] = b
	}
	return sealed, nil
}

// applySecret carries out one change and reports whether it changed a row.
func (s *Section[T]) applySecret(ctx context.Context, q Querier, name string, op secretOp, sealed []byte) (bool, error) {
	var res sql.Result
	var err error
	switch op {
	case keepSecret:
		return false, nil
	case replaceSecret:
		res, err = q.ExecContext(ctx, "INSERT INTO "+s.cfg.tables.Secrets+
			" (id, section, name, sealed, updated_at) VALUES (?, ?, ?, ?, ?)"+
			" ON CONFLICT (id) DO UPDATE SET sealed = excluded.sealed, updated_at = excluded.updated_at",
			s.secretID(name), s.name, name, sealed, sqlitedb.Millis(s.cfg.now()))
	case clearSecret:
		res, err = q.ExecContext(ctx, "DELETE FROM "+s.cfg.tables.Secrets+" WHERE id = ?", s.secretID(name))
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err //nolint:wrapcheck // the caller adds context
	}
	return n > 0, nil
}
