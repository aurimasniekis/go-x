package interactive

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path"
	"time"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/hostexec"
)

// LabelSession is the terminal label that carries a session's Claude Code
// session ID, so [Client.Adopt] and [Client.List] can recover it.
const LabelSession = "claude.session"

// Client starts and finds interactive Claude Code sessions in the terminals
// of one herdr-core. Create it with [New]. A Client is safe for concurrent
// use; it keeps no state besides its options.
type Client struct {
	core   *core.Client
	host   *hostexec.Host
	binary string
	shim   Shim
	log    *slog.Logger
	poll   time.Duration
	// secretsDir is where secrets directories are made; "" is the host's
	// temporary directory.
	secretsDir string
	hostSet    bool
}

// Option configures [New].
type Option func(*Client)

// WithHost sets the machine the terminals run on, where the secrets file is
// written. It must be the machine of the core the Client talks to; the
// default is this machine.
func WithHost(h *hostexec.Host) Option {
	return func(c *Client) {
		if h != nil {
			c.host, c.hostSet = h, true
		}
	}
}

// WithSecretsDir sets the directory on the host where [Client.Start] makes
// the 0700 directory that holds a launch's secrets file for a moment (see
// [ShimPOSIX]). It must be an absolute path the terminal's process can read,
// and should be memory-backed and private to the user, like a user's runtime
// directory.
//
// The default, when the Client runs on this machine (no [WithHost]), is
// $XDG_RUNTIME_DIR if it is set to an absolute path, else the temporary
// directory. For a host given with [WithHost] the default is that host's
// temporary directory, because this process cannot know the host's runtime
// directory.
func WithSecretsDir(dir string) Option { return func(c *Client) { c.secretsDir = dir } }

// WithBinary sets the Claude Code program to run (default "claude", looked
// up in the terminal's PATH).
func WithBinary(name string) Option {
	return func(c *Client) {
		if name != "" {
			c.binary = name
		}
	}
}

// WithShim sets how secret variables are delivered (default [ShimPOSIX]).
func WithShim(s Shim) Option { return func(c *Client) { c.shim = s } }

// WithLogger sets the logger for problems that do not fail a call, such as a
// disk error while recording. The default is silent.
func WithLogger(l *slog.Logger) Option {
	return func(c *Client) {
		if l != nil {
			c.log = l
		}
	}
}

// WithPollInterval sets how often a session is looked at where there is no
// event to wait for: [Session.Watch], and [Session.Events] on a core that
// offers no events. The default is one second.
func WithPollInterval(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.poll = d
		}
	}
}

// New returns a Client for the core c. c must not be nil.
func New(c *core.Client, opts ...Option) *Client {
	cl := &Client{
		core:   c,
		host:   hostexec.Local(),
		binary: "claude",
		log:    slog.New(slog.DiscardHandler),
		poll:   time.Second,
	}
	for _, o := range opts {
		o(cl)
	}
	if cl.secretsDir == "" && !cl.hostSet {
		if d := os.Getenv("XDG_RUNTIME_DIR"); path.IsAbs(d) {
			cl.secretsDir = d
		}
	}
	return cl
}

// Spec describes a session to start.
type Spec struct {
	// Name is the terminal's unique name (see core.RunRequest.Name).
	Name string
	// Labels are terminal labels; [LabelSession] is added and always
	// carries the session's ID, whatever Labels says.
	Labels map[string]string
	// Cwd is the working directory.
	Cwd string
	// Parent is the parent terminal; NoParent starts without one.
	Parent   string
	NoParent bool
	// Launch is the rendered launch of a claude/settings profile. Env
	// goes to the core's run request; SecretEnv never does, it goes
	// through the [Shim]; Unset is applied by env(1) before Claude starts.
	Launch settings.Launch
	// SessionID is the Claude Code session ID: a UUID in its 36-character
	// form (anything else is [ErrInvalid]). Empty starts a new
	// session under a generated one. With Resume it is required.
	SessionID string
	// Resume continues the session SessionID (--resume) instead of
	// starting it (--session-id).
	Resume bool
	// Prompt is the first message, passed as an argument.
	Prompt string
	// Size is the initial grid; Display the viewer's colors.
	Size    *core.Size
	Display *core.Display
}

// Start starts Claude Code in a new terminal and returns its session. The
// core is always told not to type notes about the terminal into its parent.
//
// When Launch has secrets, Start writes them to a 0600 file in a 0700
// directory on the host (see [WithSecretsDir]) and the shim deletes both
// before Claude Code starts; if the terminal fails to start, Start deletes
// them itself. A crash between the two, or a terminal killed before the shim
// ran, leaves them behind: see [Client.SweepSecrets].
//
// Errors: [ErrInvalid] for a bad Spec (a SessionID that is not a UUID, a
// secret named like a variable the shell treats specially, such as PATH, a
// secret value with a NUL, or a relative secrets directory are some); host errors from writing the secrets;
// a *core.Error from the core (KindNameTaken, KindSpawnFailed, ...).
func (c *Client) Start(ctx context.Context, s Spec) (*Session, error) {
	if c.core == nil {
		return nil, fmt.Errorf("%w: no core client", ErrInvalid)
	}
	id := s.SessionID
	if id != "" && !validSessionID(id) {
		return nil, fmt.Errorf("%w: SessionID %q is not a UUID", ErrInvalid, id)
	}
	switch {
	case s.Resume && id == "":
		return nil, fmt.Errorf("%w: Resume needs a SessionID", ErrInvalid)
	case id == "":
		var err error
		if id, err = newSessionID(); err != nil {
			return nil, err
		}
	}
	p, err := c.plan(s, id)
	if err != nil {
		return nil, err
	}
	dir, err := c.deliver(ctx, &p)
	if err != nil {
		return nil, err
	}
	labels := maps.Clone(s.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[LabelSession] = id
	res, err := c.core.Run(ctx, core.RunRequest{
		Argv: p.argv, Name: s.Name, Cwd: s.Cwd, Env: p.env, Labels: labels,
		Parent: s.Parent, NoParent: s.NoParent, NoNotify: true,
		Size: s.Size, Display: s.Display,
	})
	if err != nil {
		if dir != "" {
			_ = c.host.RemoveAll(context.WithoutCancel(ctx), dir)
		}
		return nil, fmt.Errorf("interactive: start: %w", err)
	}
	return &Session{c: c, id: id, term: res.Terminal}, nil
}

// Adopt returns the session of a running terminal (an address or name), such
// as one that outlived the process that started it. Its Claude session ID is
// the terminal's [LabelSession] label, empty when it has none.
//
// Errors: [ErrFinished] when the terminal is not live; a *core.Error such as
// KindNotFound.
func (c *Client) Adopt(ctx context.Context, terminal string) (*Session, error) {
	if c.core == nil {
		return nil, fmt.Errorf("%w: no core client", ErrInvalid)
	}
	t, err := c.core.Get(ctx, terminal)
	if err != nil {
		return nil, fmt.Errorf("interactive: adopt: %w", err)
	}
	if !t.Live() {
		return nil, fmt.Errorf("interactive: adopt %s: %w", terminal, ErrFinished)
	}
	return &Session{c: c, id: t.Labels[LabelSession], term: *t}, nil
}

// List returns the live terminals that carry all of labels (all live
// terminals when labels is empty) as sessions.
//
// Errors: a *core.Error from the core.
func (c *Client) List(ctx context.Context, labels map[string]string) ([]*Session, error) {
	if c.core == nil {
		return nil, fmt.Errorf("%w: no core client", ErrInvalid)
	}
	res, err := c.core.List(ctx, core.ListRequest{Labels: labels})
	if err != nil {
		return nil, fmt.Errorf("interactive: list: %w", err)
	}
	var out []*Session
	for i := range res.Terminals {
		if t := res.Terminals[i]; t.Live() {
			out = append(out, &Session{c: c, id: t.Labels[LabelSession], term: t})
		}
	}
	return out, nil
}
