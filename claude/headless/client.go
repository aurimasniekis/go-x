package headless

// Client runs claude in print mode. The zero Client runs "claude" from the
// PATH of this machine with default options; [New] sets options that
// apply to every call.
//
// A Client is safe for concurrent use and must not be copied after first
// use.
type Client struct {
	opts []Option
}

// New returns a Client whose calls apply opts first, then each call's own
// options.
func New(opts ...Option) *Client {
	return &Client{opts: append([]Option(nil), opts...)}
}

// config resolves the Client's options and then opts.
func (c *Client) config(opts []Option) *config {
	return newConfig(c.opts, opts)
}

// Command returns the command line Run, Query and Start would use with
// opts, without running anything. Agents (WithAgents), hooks and other
// callbacks travel in the initialize request and are not part of it.
// It returns an error wrapping [ErrInvalidOption] for invalid options.
func (c *Client) Command(opts ...Option) (Command, error) {
	return c.config(opts).command()
}
