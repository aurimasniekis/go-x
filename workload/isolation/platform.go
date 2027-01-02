package isolation

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/netip"
	"time"
)

var (
	// ErrBroken is matched by the error of [Instance.Wait] for a workload
	// whose isolation was lost or could no longer be confirmed. The platform
	// stops such a workload.
	ErrBroken = errors.New("isolation: isolation broken")
	// ErrStopUnconfirmed is matched, together with [ErrBroken], by the error
	// of [Instance.Wait] when the platform could not confirm that the broken
	// workload stopped, for example because it cannot reach it. The workload
	// may still run.
	ErrStopUnconfirmed = errors.New("isolation: stop not confirmed")
)

// Capabilities is what a platform can do, before anything is created.
type Capabilities struct {
	Platform string          `json:"platform"`
	Version  string          `json:"version"`
	Support  Support         `json:"support"`
	Features map[string]bool `json:"features,omitempty"` // platform-defined names, such as "network.isolated"
	Notes    []string        `json:"notes,omitempty"`
}

// Target is the platform of the workload's image, not of this process, with
// the values of GOOS, GOARCH and an image's variant such as "v7".
type Target struct{ OS, Arch, Variant string }

// String returns "os/arch" or "os/arch/variant".
func (t Target) String() string {
	s := t.OS + "/" + t.Arch
	if t.Variant != "" {
		s += "/" + t.Variant
	}
	return s
}

// Injection is a file for the workload's container: a read-only mount, or with
// Copy a file in the container's own root, which the workload can change.
type Injection struct {
	Path string // absolute, in the container
	Copy bool   // needs a writable root
	Mode fs.FileMode
	// Open returns the content for the platform of the workload's image. The
	// platform passes that Target, never its own or the caller's.
	Open func(ctx context.Context, t Target) (Blob, error)
}

// Launch is everything a platform needs to start one workload. It holds no
// policy and no secret of an upstream service.
type Launch struct {
	ID         string // the workload
	Generation int64  // grows with every start; names and labels contain both
	Image      string
	Command    []string // nil: entrypoint and command of the image
	Env        map[string]string
	WorkDir    string
	User       string
	ReadOnly   bool
	Inject     []Injection
	Wrap       []string // argument vector put before the command, such as a bootstrap
	// Ports are the TCP ports to answer on the gateway address; nil means 80
	// and 443. An empty list that is not nil is refused; for no network see
	// [NoNetworkPlatform].
	Ports   []uint16
	DNS     bool
	Subnet  netip.Prefix // address range to use; zero: the platform chooses
	Profile Profile
	// GatewayToken returns the token with which the platform's own relay
	// authenticates this workload to the gateway, and when the token expires;
	// a zero expires means that no expiry is known. The platform calls it
	// again before expires to renew the token. It may do so from another
	// goroutine and after the context of Prepare has ended, with a context of
	// its own. When renewing fails, the platform may use the token it has
	// until it expires and try again; without a valid token the workload gets
	// no access to the gateway, never access by other means.
	//
	// The token is for the platform alone: it must never reach the workload
	// in its environment, files, labels or command, nor appear in logs,
	// errors, reports or capabilities. A platform that needs a token refuses a
	// nil value in Prepare; one that does not ignores it.
	GatewayToken func(ctx context.Context) (token string, expires time.Time, err error)
}

// Platform starts isolated workloads. A method that fails leaves nothing
// behind. When the platform cannot remove something, it says so in the error
// and Sweep removes it later. Removing never depends on the caller's context:
// a method whose context has ended still cleans up what it was removing, with
// a timeout of its own.
// Implementations are safe for concurrent use.
//
// The package isolationtest checks an implementation against this contract.
type Platform interface {
	// Capabilities reports what the platform can do. It creates nothing and
	// changes nothing.
	Capabilities(ctx context.Context) (Capabilities, error)
	// Validate checks the platform against p before anything for a workload
	// exists. Unlike Capabilities it may create objects, such as a network and
	// a probe, and it removes all of them before it returns, also when it
	// fails. The report lists the waivers of p. When the report does not pass
	// p, Validate returns the report together with its [*RefusedError].
	Validate(ctx context.Context, p Profile) (Report, error)
	// Prepare creates everything but the workload's process, and checks it. It
	// returns a [*RefusedError] when the report does not pass l.Profile. It
	// fails when an instance with the same ID and Generation exists, and
	// leaves that one as it is: generations never share objects.
	Prepare(ctx context.Context, l Launch) (Instance, error)
	// Sweep removes what earlier processes left. keep says what still runs: it
	// is asked about each workload generation that Sweep finds, and what it
	// returns true for stays untouched. Sweep returns the number of workload
	// generations it removed. A nil keep is an error: it would remove all.
	// Sweep is maintenance: with a context that has ended it may return an
	// error without having removed everything, and what is left stays for the
	// next Sweep.
	Sweep(ctx context.Context, keep func(id string, generation int64) bool) (int, error)
}

// NoNetworkPlatform is a [Platform] that can also run a workload without any
// network: it reaches nothing, not even the gateway. Assert a Platform to it;
// one that does not implement it cannot run such a workload.
//
// A type that wraps a Platform by embedding the Platform interface hides this
// one. Do not embed a concrete platform in a wrapper: its methods come along,
// and PrepareNoNetwork then goes around what the wrapper's Prepare adds.
type NoNetworkPlatform interface {
	Platform
	// ValidateNoNetwork is Validate for workloads without a network.
	ValidateNoNetwork(ctx context.Context, p Profile) (Report, error)
	// PrepareNoNetwork is Prepare for a workload without a network. It refuses
	// a Launch with Ports, DNS, Subnet or GatewayToken. Report.NoNetwork of
	// the instance is true.
	PrepareNoNetwork(ctx context.Context, l Launch) (Instance, error)
}

// LogFollower is an [Instance] whose output can be followed. Assert an
// Instance to it. A type that wraps an Instance by embedding the Instance
// interface hides this one; one that embeds a concrete instance brings
// FollowLogs along, past what the wrapper's Logs adds. Implementations are
// safe for concurrent use.
type LogFollower interface {
	// FollowLogs writes the output so far and then what comes, until the
	// workload has ended and all of it is written (nil), ctx ends, or the
	// output can no longer be read. It fails before Start. A platform that
	// keeps both streams in one log writes all of it to stdout. The limits of
	// the platform's logs apply: output that was rotated away is not seen.
	// nil says only that the output is complete: how the workload ended, and
	// whether it broke, is for [Instance.Wait] to say. A call after Close may
	// fail.
	FollowLogs(ctx context.Context, stdout, stderr io.Writer) error
}

// Instance is a prepared workload. Implementations are safe for concurrent
// use.
type Instance interface {
	// Report is the result of the checks of this instance. It lists the
	// waivers of the profile.
	Report() Report
	// Start runs the workload. It repeats the checks that can have changed and
	// returns a [*RefusedError] instead of starting when one fails. A Start
	// that fails removes everything of the instance. A second Start of a
	// workload that was started returns an error and leaves it as it is.
	Start(ctx context.Context) error
	// Wait blocks until the workload has stopped, or until the platform, after
	// closing Broken, has given up confirming that it stopped. After Broken
	// was closed Wait returns an error that says why and matches [ErrBroken].
	// When the error also matches [ErrStopUnconfirmed] the workload may still
	// run, the exit code says nothing, and Close or Sweep has yet to stop it.
	// Without that match the workload has stopped.
	Wait(ctx context.Context) (exitCode int, err error)
	// Broken is closed as soon as the isolation is lost or can no longer be
	// confirmed. The platform then stops the workload, but a closed Broken
	// does not mean that it has stopped: the error of Wait says whether that
	// is confirmed. What the platform cannot remove waits for Sweep.
	Broken() <-chan struct{}
	// Logs writes the output of the workload.
	Logs(ctx context.Context, stdout, stderr io.Writer) error
	// Close stops the workload and removes everything of the instance, also
	// when ctx has ended: it then works with a bounded time of its own, and may
	// return an error although nothing is left. When it cannot remove something
	// it returns an error. Calling it again after it succeeded, or after a
	// failed Start, returns nil.
	Close(ctx context.Context) error
}
