package memory

import "errors"

// Errors returned by this package. Test for them with [errors.Is]; the
// concrete error wraps them with the scope, path or revision involved. No
// error message ever contains note content.
var (
	// ErrNotFound means a revision, object, path or head does not exist.
	ErrNotFound = errors.New("memory: not found")

	// ErrHeadMoved is returned by [Heads.Swap] when the head is no longer the
	// expected revision. [Store.Commit] handles it by checking again.
	ErrHeadMoved = errors.New("memory: head moved")

	// ErrConflict means a commit changes a file that has changed since the
	// commit was based on it, like a rejected git push. The error is a
	// [*ConflictError] carrying the current versions; nothing was written
	// and nothing is merged. Read the current files, redo the change and
	// commit again with the new base. Creating a file that exists conflicts
	// too.
	ErrConflict = errors.New("memory: conflict")

	// ErrBusy means a commit lost the compare-and-swap race more times than
	// the retry limit allows ([WithRetries]). Nothing was committed; the
	// commit can be retried.
	ErrBusy = errors.New("memory: too many concurrent commits")

	// ErrTooLarge means a note, a commit or the resulting collection is over
	// a [Limits] value.
	ErrTooLarge = errors.New("memory: over the size limit")

	// ErrForbiddenPath means a path is invalid, reserved or not allowed in
	// memory: see [Store.Commit] for the rules.
	ErrForbiddenPath = errors.New("memory: forbidden path")

	// ErrInvalidContent means content is not UTF-8 text (or contains NUL
	// bytes).
	ErrInvalidContent = errors.New("memory: content is not UTF-8 text")

	// ErrSecret means the secret scan found a secret in a change and the
	// secret policy is [SecretReject]. The error names the path and line,
	// never the value.
	ErrSecret = errors.New("memory: secret found")

	// ErrReadOnly means a session tried to change a collection it mounted
	// read-only.
	ErrReadOnly = errors.New("memory: read-only mount")

	// ErrInvalidScope means a scope is empty, too long or has an invalid
	// segment, or a session does not mount it.
	ErrInvalidScope = errors.New("memory: invalid scope")

	// ErrUncommitted means [Session.Close] found changes it could not
	// commit; the session folder is kept.
	ErrUncommitted = errors.New("memory: uncommitted changes")

	// ErrCorrupt means a stored object does not match its hash or cannot be
	// decoded.
	ErrCorrupt = errors.New("memory: corrupt object")

	// ErrInvalidNote means a note's frontmatter is not in the supported YAML
	// subset, or a known key has a value of the wrong type.
	ErrInvalidNote = errors.New("memory: invalid note")

	// ErrSchemaMismatch means a SQL table is missing or has different
	// columns than [SQL.Schema] creates, for example a table from a version
	// that stored times in nanoseconds.
	ErrSchemaMismatch = errors.New("memory: SQL schema mismatch")

	// ErrInvalidOption means an option or argument value is not valid.
	ErrInvalidOption = errors.New("memory: invalid option")
)
