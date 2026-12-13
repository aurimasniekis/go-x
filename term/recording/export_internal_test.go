package recording

// WithSync replaces how the Writer syncs files (dir false) and directories
// (dir true), so tests can watch and fail the syncs.
func WithSync(sync func(path string, dir bool) error) Option {
	return func(c *config) { c.sync = sync }
}
