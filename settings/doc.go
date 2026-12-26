// Package settings keeps an application's editable settings as typed sections
// in SQLite: the values of a section as one JSON document with a version for
// optimistic concurrency, and its secrets sealed in a table of their own.
//
// A section is declared once with [Define] or [MustDefine]: a name, a struct
// type T with its defaults, an optional validator and the names of its
// secrets ([Secrets]). The returned [Section] reads and writes through a
// [Querier] the caller provides:
//
//   - [Section.Get] returns the values, the defaults where nothing is stored,
//     and their [Version].
//   - [Section.Put] validates and stores values and secret changes, if the
//     version still matches. Run it in a transaction.
//   - [Section.Secret] opens one secret; [Section.SecretsSet] says which are
//     set without opening them.
//
// Secrets are write-only for clients: a [SecretChange] keeps, replaces or
// clears one, an empty string keeps it, and only an explicit clear removes it.
// Values are never part of an error, and secrets never part of a [Result].
//
// # Schema
//
// [Install] creates the two STRICT tables, or copy [Schema] into the
// service's own migrations and check it with [Verify]. The default names are
// settings_sections and settings_secrets; [WithTables] sets others and
// [SchemaFor] returns the SQL for them. updated_at columns are INTEGER Unix
// milliseconds. A secret's ID is its section and name joined by "/", and its
// sealed value is bound to that ID with keyring.AAD("settings", id). Renaming
// a section or secret therefore means sealing its value again, and each table
// set needs a keyring purpose of its own (see [Secrets]).
//
// # Errors
//
// Errors wrap a sentinel in an application error code of the apperr module, so
// errors.Is works and the HTTP status follows: [ErrVersion] (412, or 428 when
// no version was given), [ErrInvalid] (400 for refused input, 500 for a stored
// value that no longer decodes), [ErrUnknownSecret] (400), [ErrSecretNotSet]
// (404) and [ErrSecretUnreadable] (500).
//
// # Concurrency and zero values
//
// A [Section] is immutable and safe for concurrent use, and by several
// processes sharing the database; its validator and [Sealer] must be safe for
// concurrent use too. The zero Section is not usable. The zero [Version] means
// "not stored yet" and the zero [SecretChange] means "keep".
package settings
