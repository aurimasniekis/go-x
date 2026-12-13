package keyring

import "errors"

// Errors returned by the keyring. Branch on them with [errors.Is]; the
// wrapped messages name purposes, versions and wrapper IDs, never key
// material or plaintext.
var (
	// ErrUnknownPurpose is returned when a purpose has no loaded key: it
	// was not passed to [Load] and has no keys in the store, or the
	// [Keyring] is the zero value.
	ErrUnknownPurpose = errors.New("keyring: unknown purpose")
	// ErrInvalidPurpose is returned by [Load] for a purpose name that is
	// empty, longer than 64 bytes or not made of a-z, 0-9, '.', '_', '-'.
	ErrInvalidPurpose = errors.New("keyring: invalid purpose")
	// ErrUnknownVersion is returned when a sealed value or tag names a key
	// version that is not loaded: it was retired, or another process
	// rotated and this one has not called [Keyring.Reload] yet.
	ErrUnknownVersion = errors.New("keyring: unknown key version")
	// ErrMalformed is returned for a sealed value, tag, wrapped key or
	// stored key that does not have the expected format.
	ErrMalformed = errors.New("keyring: malformed value")
	// ErrDecrypt is returned when authenticated decryption fails: the
	// ciphertext or its additional data was changed, or it was sealed
	// under another key. [KeyWrapper] implementations return it from
	// Unwrap for the same reasons.
	ErrDecrypt = errors.New("keyring: decryption failed")
	// ErrWrongWrapper is returned when the stored keys or the canary were
	// wrapped by another key-encryption key than the configured
	// [KeyWrapper], or cannot be unwrapped by it.
	ErrWrongWrapper = errors.New("keyring: keys are not wrapped by this key wrapper")
	// ErrKeysMissing is returned by [Load] when the store has a canary but
	// no keys, or no key of a purpose the canary records: keys were lost,
	// and creating new ones would make every sealed value unreadable. A
	// purpose recorded in the canary can never be dropped: deleting its
	// rows makes every Load fail with this error.
	ErrKeysMissing = errors.New("keyring: canary present but no keys in the store")
	// ErrActiveKey is returned by [Keyring.Retire] for the active version
	// of a purpose, which must stay until a newer version replaces it.
	ErrActiveKey = errors.New("keyring: cannot retire the active key")
	// ErrNotLoaded is returned by the zero [Keyring] for operations that
	// need a store, and by [Keyring.Reload] on it. Use [Load].
	ErrNotLoaded = errors.New("keyring: not loaded")
	// ErrInvalidKEK is returned for key-encryption key material that is
	// not 32 bytes, all zero, or not valid base64.
	ErrInvalidKEK = errors.New("keyring: invalid key-encryption key")
	// ErrKEKFile is returned by [LoadKEK], [WriteKEKFile] and [DevKEKFile]
	// for a key file that cannot be used: it is not a regular file, is
	// readable by group or others, is too large, cannot be read, or (for
	// writing) already exists or cannot be created. The cause is wrapped,
	// so errors.Is(err, fs.ErrNotExist) and errors.Is(err, fs.ErrExist)
	// work. The message never contains key material.
	ErrKEKFile = errors.New("keyring: unusable key file")
	// ErrKEKNotSet is returned by [LoadKEKEnv] when the environment
	// variable is unset or empty.
	ErrKEKNotSet = errors.New("keyring: key-encryption key not set")
	// ErrSameWrapper is returned by [RotateWrapper] when both wrappers
	// have the same ID.
	ErrSameWrapper = errors.New("keyring: old and new key wrappers are the same")

	// ErrNotFound is returned by [KeyStore] implementations when a key or
	// the canary does not exist.
	ErrNotFound = errors.New("keyring: not found")
	// ErrConflict is returned by [KeyStore] implementations when a write
	// lost a race: the key version already exists, or the row changed
	// since it was read. The keyring returns it (wrapped) when another
	// process rotated or rewrapped at the same time.
	ErrConflict = errors.New("keyring: conflicting change")
)
