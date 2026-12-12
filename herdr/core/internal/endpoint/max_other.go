//go:build !(darwin || freebsd || netbsd || openbsd || dragonfly)

package endpoint

// MaxSocketPath is the longest Unix socket path here: sun_path minus its
// NUL.
const MaxSocketPath = 107
