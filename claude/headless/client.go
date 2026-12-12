package headless

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"sync"

	"github.com/aurimasniekis/go-x/hostexec"
)

// Client runs claude in print mode. The zero Client runs "claude" from the
// PATH of this machine with default options; [New] sets options that
// apply to every call.
//
// A Client is safe for concurrent use and must not be copied after first
// use.
type Client struct {
	opts []Option

	mu       sync.Mutex
	versions map[versionKey]Version
}

// sessionStateEnv makes the CLI report session state changes, marked
// sdk_host_only, as the official SDKs ask it to.
const sessionStateEnv = "CLAUDE_CODE_SDK_READS_SESSION_STATE"

// versionKey identifies the CLI whose version was cached.
type versionKey struct {
	host   *hostexec.Host
	binary string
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
// It returns an error wrapping [ErrInvalidOption] for invalid options,
// and [ErrNoTarget] when WithConfigFS or WithFiles has an empty target.
func (c *Client) Command(opts ...Option) (Command, error) {
	return c.config(opts).command()
}

// Run sends prompt to a new claude process, reads every message and
// returns the last result.
//
// When the result is an error (Result.IsError), Run returns both the
// *Result and a [*ResultError]. Otherwise it returns an [*ExitError] if
// claude failed (with the last result, if there was one), [ErrNoResult]
// if the output ended without a result, ctx's error, wrapped, if ctx ended
// first (see Query for how the process is stopped), or the errors of
// Query and Start.
func (c *Client) Run(ctx context.Context, prompt string, opts ...Option) (*Result, error) {
	var last *Result
	for m, err := range c.Query(ctx, prompt, opts...) {
		if err != nil {
			if re, ok := errors.AsType[*ResultError](err); ok && re.Result != nil {
				return re.Result, err
			}
			return last, err
		}
		if r, ok := m.(*Result); ok {
			last = r
		}
	}
	return last, nil
}

// Query sends prompt to a new claude process and yields every message it
// writes, until the process exits. The process starts when the loop
// starts. Standard input is closed after the first result, or, when
// callbacks are registered, once the CLI reports the session idle, so
// that background tasks can still be answered. A result ends a turn, not
// necessarily the run.
//
// If the run fails, the last pair is (nil, err), with the errors
// described for Run and [Client.Start]. When ctx ends or the loop breaks
// early, Query interrupts the turn (unless WithNoInterrupt), closes
// standard input, and escalates to SIGTERM and SIGKILL, waiting the
// shutdown grace period (WithShutdownGrace) before each step; it returns
// only after the process and every goroutine are gone.
func (c *Client) Query(ctx context.Context, prompt string, opts ...Option) iter.Seq2[Message, error] {
	return func(yield func(Message, error) bool) {
		s, err := c.start(ctx, opts, true)
		if err != nil {
			yield(nil, err)
			return
		}
		if _, err := s.SendText(ctx, prompt); err != nil {
			s.shutdown(ctx, false)
			if werr := s.Wait(); werr != nil && !errors.Is(werr, ErrNoResult) {
				err = werr
			}
			yield(nil, err)
			return
		}
		for {
			m, err := s.next(ctx)
			if errors.Is(err, errEnd) {
				if err := s.Wait(); err != nil {
					yield(nil, err)
				}
				return
			}
			if err != nil {
				s.shutdown(ctx, true)
				_ = s.Wait()
				yield(nil, err)
				return
			}
			if !yield(m, nil) {
				s.shutdown(ctx, true)
				_ = s.Wait()
				return
			}
		}
	}
}

// start resolves options, checks the version and starts a session.
func (c *Client) start(ctx context.Context, opts []Option, oneShot bool) (*Session, error) {
	cfg := c.config(opts)
	if oneShot && cfg.hasCallbacks() && !slices.ContainsFunc(cfg.env, func(kv string) bool {
		return strings.HasPrefix(kv, sessionStateEnv+"=")
	}) {
		// Ask for session state events, so that input stays open until the
		// CLI is idle and callbacks of background work can be answered.
		cfg.env = append(cfg.env, sessionStateEnv+"=1")
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if (cfg.minVersion != Version{}) {
		have, err := c.version(ctx, cfg)
		if err != nil {
			return nil, err
		}
		if have.Compare(cfg.minVersion) < 0 {
			return nil, &VersionError{Have: have, Need: cfg.minVersion}
		}
	}
	s := newSession(cfg, oneShot)
	cleanup, err := cfg.uploadAll(ctx, s.log)
	if err != nil {
		return nil, err
	}
	s.cleanup = cleanup
	cmd, err := cfg.command()
	if err != nil {
		cleanup()
		return nil, err
	}
	if err := s.launch(ctx, cmd); err != nil {
		return nil, err
	}
	if err := s.initialize(ctx); err != nil {
		if ctx.Err() != nil {
			s.fail(err)
		} else {
			s.shutdown(ctx, false)
		}
		if werr := s.Wait(); werr != nil && !errors.Is(werr, ErrNoResult) && ctx.Err() == nil {
			return nil, werr
		}
		return nil, fmt.Errorf("headless: initialize: %w", err)
	}
	return s, nil
}

// Version runs "claude --version" on the target and parses its output.
// The result is cached per Client, host and binary. It returns an error
// wrapping [ErrNotFound] when there is no claude, [ErrInvalidVersion] for
// unexpected output, or an [*ExitError].
func (c *Client) Version(ctx context.Context) (Version, error) {
	return c.version(ctx, c.config(nil))
}

func (c *Client) version(ctx context.Context, cfg *config) (Version, error) {
	key := versionKey{cfg.host, cfg.binary}
	c.mu.Lock()
	v, ok := c.versions[key]
	c.mu.Unlock()
	if ok {
		return v, nil
	}
	h := cfg.host
	if h == nil {
		h = hostexec.Local()
	}
	cmd := h.Command(cfg.binary, "--version")
	cmd.Env, cmd.Unset, cmd.Dir = cfg.environ(), cfg.unset, cfg.dir
	// Own writers rather than Output: hostexec may still be copying into
	// them when Start fails, so they must be safe for concurrent use.
	out, stderr := &lineWriter{}, &lineWriter{}
	cmd.Stdout, cmd.Stderr = out, stderr
	if err := cmd.Run(ctx); err != nil {
		if ee, ok := errors.AsType[*hostexec.ExitError](err); ok {
			return Version{}, &ExitError{Code: ee.Code, Signal: ee.Signal, Stderr: stderr.String()}
		}
		return Version{}, startError(err)
	}
	v, err := ParseVersion(out.String())
	if err != nil {
		return Version{}, err
	}
	c.mu.Lock()
	if c.versions == nil {
		c.versions = map[versionKey]Version{}
	}
	c.versions[key] = v
	c.mu.Unlock()
	return v, nil
}
