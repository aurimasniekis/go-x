package settings

import (
	"errors"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Errors returned (wrapped) by this module; test with errors.Is.
var (
	// ErrInvalidOption means an invalid argument: a section or secret name,
	// a settings type, an option, a table name, a nil database, or a
	// Querier that cannot be a transaction given to [Section.Put].
	ErrInvalidOption = errors.New("settings: invalid option")
	// ErrVersion means the version given to [Section.Put] is not the stored
	// one (someone else wrote in between), or that [ParseETag] got no
	// version or one that cannot match.
	ErrVersion = errors.New("settings: version mismatch")
	// ErrInvalid means values the validator refused or that cannot be
	// encoded, a malformed [SecretChange], a secret replaced with the redaction
	// placeholder, or a stored value that is not a JSON object or no longer
	// decodes into the section's type.
	ErrInvalid = errors.New("settings: invalid value")
	// ErrUnknownSecret means a secret name the section does not declare.
	ErrUnknownSecret = errors.New("settings: unknown secret")
	// ErrSecretNotSet means a declared secret has no stored value.
	ErrSecretNotSet = errors.New("settings: secret not set")
	// ErrSecretUnreadable means a stored secret cannot be opened: the key is
	// gone, or the value was altered or moved from another row.
	ErrSecretUnreadable = errors.New("settings: secret unreadable")
)

// Errors returned (wrapped) by [Install] and [Verify]. They are the sqlitedb
// errors, so a check against either package works.
var (
	// ErrTableMissing means a table does not exist.
	ErrTableMissing = sqlitedb.ErrTableMissing
	// ErrSchemaMismatch means a table exists but its columns differ from
	// [Schema], or it is not a STRICT table.
	ErrSchemaMismatch = sqlitedb.ErrSchemaMismatch
)
