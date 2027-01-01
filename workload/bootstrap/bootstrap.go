package bootstrap

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"

	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/identity"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// Protocol is the version of the configuration documents. A binary refuses one
// it does not know, with exit code [ExitError].
const Protocol = identity.Protocol

// The exit codes of the binary. The first three mean what they mean to Docker.
// The exec role replaces itself with the command, so that any other code of a
// workload is the command's own, with one exception: the Go runtime ends the
// binary with 2 when it cannot start, for example on a GOMEMLIMIT that it
// cannot read. The command did not run then, and the code looks like its own.
const (
	ExitError         = 125 // the bootstrap failed: usage, configuration or protocol
	ExitCannotExec    = 126 // the command was found and cannot be executed
	ExitNotFound      = 127 // the command was not found
	ExitInterfaceLost = 75  // relay: its interface is gone, start it again
)

// The errors of this package.
var (
	// ErrNoBinary reports a target without a binary.
	ErrNoBinary = errors.New("bootstrap: no binary for the target")
	// ErrInvalidBinary reports a file that is not a bootstrap binary, or not
	// one that can be delivered, and a manifest that cannot be used.
	ErrInvalidBinary = errors.New("bootstrap: invalid binary")
	// ErrChecksum reports content that does not have the recorded size and
	// checksum.
	ErrChecksum = errors.New("bootstrap: checksum mismatch")
	// ErrTargetMismatch reports a binary for another platform than the one it
	// was named or asked for.
	ErrTargetMismatch = errors.New("bootstrap: binary is for another target")
	// ErrProtocol reports a protocol that this package does not know.
	ErrProtocol = errors.New("bootstrap: unknown protocol")
	// ErrInvalidConfig reports a [Config] or [RelayConfig] that cannot be used.
	ErrInvalidConfig = errors.New("bootstrap: invalid configuration")
)

// Target is a platform to build for or to deliver to, with the values of GOOS,
// GOARCH and an image's variant such as "v8". It converts to and from
// isolation.Target.
type Target struct{ OS, Arch, Variant string }

// String returns "os/arch" or "os/arch/variant".
func (t Target) String() string { return isolation.Target(t).String() }

// Artifact is a bootstrap binary.
type Artifact struct {
	Target   Target
	Version  string // module version, "(devel)" when built from sources
	Protocol int
	Size     int64
	SHA256   [32]byte
	// Open returns the content. An Artifact of this package can be opened any
	// number of times; close what it returns.
	Open func() (io.ReadCloser, error)
}

// Blob returns the content in the form that a platform transfers, which checks
// Size and SHA256. It returns [ErrInvalidBinary] without an Open, or the error
// of Open.
func (a Artifact) Blob() (isolation.Blob, error) {
	if a.Open == nil {
		return isolation.Blob{}, errNoOpen
	}
	body, err := a.Open()
	if err != nil {
		return isolation.Blob{}, wrap("open binary", err)
	}
	return isolation.Blob{Body: body, Size: a.Size, SHA256: a.SHA256}, nil
}

// BinaryProvider finds the binary for a target. It returns [ErrNoBinary] for a
// target it lacks, and never another architecture instead. It must be safe for
// concurrent use.
//
// An implementation must pass the content it got through [FromBytes] and
// answer with what that provider resolves: [Injection] believes the Target of
// an Artifact, and looks at nothing of its content.
type BinaryProvider interface {
	Resolve(ctx context.Context, t Target) (Artifact, error)
}

// Wrap returns the argument vector to put before the command of a workload,
// for a binary at path in its container. It is the Wrap of an
// isolation.Launch.
func Wrap(path string) []string { return []string{path, "exec", "--"} }

// Injection returns a read-only, executable file at path whose content is the
// binary of p for the platform of the workload's image. Its Open returns the
// errors of p.Resolve, [ErrTargetMismatch] when p answers with another
// operating system or architecture, and those of [Artifact.Blob]. A nil p
// gives [ErrNoBinary].
func Injection(p BinaryProvider, path string) isolation.Injection {
	return isolation.Injection{
		Path: path,
		Mode: fs.FileMode(0o555),
		Open: func(ctx context.Context, t isolation.Target) (isolation.Blob, error) {
			if p == nil {
				return isolation.Blob{}, ErrNoBinary
			}
			a, err := p.Resolve(ctx, Target(t))
			if err != nil {
				return isolation.Blob{}, wrap("resolve "+t.String(), err)
			}
			if a.Target.OS != t.OS || a.Target.Arch != t.Arch {
				return isolation.Blob{}, mismatch(Target(t), a.Target)
			}
			return a.Blob()
		},
	}
}

// opener returns the Open of an Artifact that holds its content in memory.
func opener(b []byte) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
}
