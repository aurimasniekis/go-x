package sqlkeystore

import "errors"

var (
	// ErrInvalidColumn is returned (wrapped) by [ResealColumns] and
	// [VersionsInUse] for a [Column] whose table, ID column or blob column
	// is not a plain SQL identifier (letters, digits and underscores, not
	// starting with a digit, at most 64 bytes) or whose purpose is empty.
	ErrInvalidColumn = errors.New("sqlkeystore: invalid column")
	// ErrInvalidOption is returned (wrapped) by [ResealColumns] for a batch
	// size below 1.
	ErrInvalidOption = errors.New("sqlkeystore: invalid option")
)
