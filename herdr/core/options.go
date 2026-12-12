package core

import (
	"log/slog"
	"os"
	"slices"
)

// Option configures NewClient, Dial, DialSocket and DialCommand. Each
// option's doc comment says which of them it affects; the others ignore it.
type Option func(*options)

type options struct {
	session     string
	logger      *slog.Logger
	lookupEnv   func(string) (string, bool)
	connect     []string
	connectEnv  []string
	noAutostart bool
	caller      string
}

func newOptions(opts []Option) options {
	o := options{lookupEnv: os.LookupEnv}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	if o.logger == nil {
		o.logger = slog.New(slog.DiscardHandler)
	}
	if o.lookupEnv == nil {
		o.lookupEnv = os.LookupEnv
	}
	return o
}

// WithSession selects the hc session: the core Dial resolves the socket
// of, and the one DialCommand passes to "hc connect --session". The
// default is HC_SESSION (read through WithLookupEnv) for Dial, else
// "default"; DialCommand passes no --session, so the far side's own
// HC_SESSION applies.
func WithSession(name string) Option {
	return func(o *options) { o.session = name }
}

// WithLogger sets the logger for debug records about protocol oddities:
// frames for unknown channels, requests from the core, unreadable event
// lines. A nil logger, the default, keeps the Client silent.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) { o.logger = l }
}

// WithLookupEnv sets how Dial reads environment variables (HC_SOCKET,
// HC_SESSION, XDG_*, HOME). The default is os.LookupEnv. Use it to resolve
// another environment's socket, or in tests.
func WithLookupEnv(f func(string) (string, bool)) Option {
	return func(o *options) { o.lookupEnv = f }
}

// WithConnectCommand sets the program and arguments DialCommand runs
// instead of looking up herdr-core: for example "/opt/hc/bin/hc",
// "connect". The arguments are used as given; WithSession then adds
// nothing.
func WithConnectCommand(argv ...string) Option {
	return func(o *options) { o.connect = slices.Clone(argv) }
}

// WithConnectEnv sets "NAME=value" environment entries for the program
// DialCommand runs, through env(1). They appear on the target's command
// line, so they must not be secrets; a Home's variables (Home.CLI's
// Env, or Home.Env for this machine), which only name paths and a
// session, are the intended use.
func WithConnectEnv(kv ...string) Option {
	return func(o *options) { o.connectEnv = slices.Clone(kv) }
}

// WithNoAutostart makes DialCommand fail with ErrNotRunning instead of
// starting a core when the target has none. "hc connect" starts a core
// on its own when nobody listens, and that core inherits the connecting
// command's environment; with this option DialCommand first resolves
// the session's endpoint on the target and checks that it exists. The
// check is best effort: a stale endpoint left by a crashed core passes
// it.
func WithNoAutostart() Option {
	return func(o *options) { o.noAutostart = true }
}

// WithCaller sets who is calling, as a terminal address such as "t3":
// the Client sends it as "caller" on terminal.run, get, kill, rm, read,
// send, wait, keys and attach, the methods whose schema has that
// parameter. Other methods, such as Interrupt, Keep and Label, have no
// caller in herdr-core's schema and are sent without it. A terminal run
// by a caller becomes its child, a parent that reads its child has seen
// its news, and a wait after a send from the same caller waits for that
// send's turn. The default is none. See CallerFromEnv.
func WithCaller(address string) Option {
	return func(o *options) { o.caller = address }
}

// CallerFromEnv returns the caller address for a program running inside
// a terminal of the core at socket: HC_TERMINAL_ID, when HC_TERMINAL_SOCKET
// names that same socket, else "". lookupEnv is typically os.LookupEnv.
func CallerFromEnv(lookupEnv func(string) (string, bool), socket string) string {
	if lookupEnv == nil {
		return ""
	}
	own, ok := lookupEnv("HC_TERMINAL_SOCKET")
	if !ok || own != socket {
		return ""
	}
	id, _ := lookupEnv("HC_TERMINAL_ID")
	return id
}
