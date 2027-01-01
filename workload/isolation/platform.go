package isolation

import (
	"context"
	"io"
	"io/fs"
	"net/netip"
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
	Ports      []uint16 // TCP ports to answer on the gateway address; default 80 and 443
	DNS        bool
	Subnet     netip.Prefix // address range to use; zero: the platform chooses
	Profile    Profile
}

// Platform starts isolated workloads. Every method that fails leaves nothing
// behind. Implementations are safe for concurrent use.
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
	Sweep(ctx context.Context, keep func(id string, generation int64) bool) (int, error)
}

// Instance is a prepared workload. Implementations are safe for concurrent
// use.
type Instance interface {
	// Report is the result of the checks of this instance. It lists the
	// waivers of the profile.
	Report() Report
	// Start runs the workload. It repeats the checks that can have changed and
	// returns a [*RefusedError] instead of starting when one fails. A Start
	// that fails removes everything of the instance.
	Start(ctx context.Context) error
	// Wait blocks until the workload has stopped.
	Wait(ctx context.Context) (exitCode int, err error)
	// Broken is closed when a guarantee stops holding; the platform has stopped
	// the workload by then.
	Broken() <-chan struct{}
	// Logs writes the output of the workload.
	Logs(ctx context.Context, stdout, stderr io.Writer) error
	// Close stops the workload and removes everything of the instance. Calling
	// it again, or after a failed Start, returns nil.
	Close(ctx context.Context) error
}
