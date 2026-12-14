package settings

import "errors"

var (
	// ErrInvalid is wrapped by errors for a profile, layout or bundle that
	// cannot be rendered or applied: a bad name, a missing field, two
	// exclusive fields set, a value TOML cannot hold.
	ErrInvalid = errors.New("settings: invalid")
	// ErrPath is wrapped by [Apply] errors for a root that is not a clean
	// absolute path and for a path that leaves the root, including through
	// a symbolic link.
	ErrPath = errors.New("settings: path outside root")
	// ErrManifest is wrapped by [Apply] errors when the manifest of an
	// earlier Apply cannot be read, so what it owned is unknown.
	ErrManifest = errors.New("settings: unreadable manifest")
	// ErrNoSession is returned by [FindSession] when no session file
	// matches.
	ErrNoSession = errors.New("settings: no session found")
)
