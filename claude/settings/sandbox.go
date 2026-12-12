package settings

import (
	"encoding/json"
	"fmt"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
)

// Sandbox is the sandbox setting: OS-level isolation of Bash commands.
//
// Keys without a typed field round-trip through Extra. Not safe for
// concurrent mutation.
type Sandbox struct {
	// Enabled turns the sandbox on.
	Enabled *bool `json:"enabled,omitempty"`
	// FailIfUnavailable refuses to start when the sandbox cannot run.
	FailIfUnavailable *bool `json:"failIfUnavailable,omitempty"`
	// AutoAllowBashIfSandboxed runs sandboxed commands without asking.
	AutoAllowBashIfSandboxed *bool `json:"autoAllowBashIfSandboxed,omitempty"`
	// AllowUnsandboxedCommands lets commands retry outside the sandbox.
	AllowUnsandboxedCommands *bool `json:"allowUnsandboxedCommands,omitempty"`
	// ExcludedCommands run outside the sandbox.
	ExcludedCommands []string `json:"excludedCommands,omitempty"`
	// Filesystem limits file access.
	Filesystem *SandboxFilesystem `json:"filesystem,omitempty"`
	// Network limits network access.
	Network *SandboxNetwork `json:"network,omitempty"`
	// Extra holds every other key as raw JSON.
	Extra map[string]json.RawMessage `json:"-"`
}

// SandboxFilesystem is sandbox.filesystem. Lists from every scope are
// concatenated.
//
// Keys without a typed field round-trip through Extra. Not safe for
// concurrent mutation.
type SandboxFilesystem struct {
	// AllowWrite lists paths sandboxed commands may write.
	AllowWrite []string `json:"allowWrite,omitempty"`
	// DenyWrite lists paths sandboxed commands may not write.
	DenyWrite []string `json:"denyWrite,omitempty"`
	// DenyRead lists paths sandboxed commands may not read.
	DenyRead []string `json:"denyRead,omitempty"`
	// AllowRead re-allows paths inside DenyRead.
	AllowRead []string `json:"allowRead,omitempty"`
	// Extra holds every other key as raw JSON.
	Extra map[string]json.RawMessage `json:"-"`
}

// SandboxNetwork is sandbox.network. Lists from every scope are
// concatenated.
//
// Keys without a typed field round-trip through Extra. Not safe for
// concurrent mutation.
type SandboxNetwork struct {
	// AllowedDomains lists domains sandboxed commands may reach.
	AllowedDomains []string `json:"allowedDomains,omitempty"`
	// DeniedDomains lists domains sandboxed commands may not reach.
	DeniedDomains []string `json:"deniedDomains,omitempty"`
	// AllowUnixSockets lists Unix sockets sandboxed commands may use.
	AllowUnixSockets []string `json:"allowUnixSockets,omitempty"`
	// AllowLocalBinding lets sandboxed commands bind local ports.
	AllowLocalBinding *bool `json:"allowLocalBinding,omitempty"`
	// Extra holds every other key as raw JSON.
	Extra map[string]json.RawMessage `json:"-"`
}

// MarshalJSON encodes s with sorted keys, Extra included.
func (s Sandbox) MarshalJSON() ([]byte, error) {
	type plain Sandbox
	return jsonobj.Marshal((*plain)(&s), s.Extra)
}

// UnmarshalJSON decodes a sandbox object; unknown keys go to Extra. It
// returns an error wrapping [ErrSyntax] for malformed input.
func (s *Sandbox) UnmarshalJSON(data []byte) error {
	type plain Sandbox
	var v plain
	extra, err := jsonobj.Unmarshal(data, &v)
	if err != nil {
		return fmt.Errorf("%w: sandbox: %w", ErrSyntax, err)
	}
	v.Extra = extra
	*s = Sandbox(v)
	return nil
}

// MarshalJSON encodes f with sorted keys, Extra included.
func (f SandboxFilesystem) MarshalJSON() ([]byte, error) {
	type plain SandboxFilesystem
	return jsonobj.Marshal((*plain)(&f), f.Extra)
}

// UnmarshalJSON decodes a sandbox.filesystem object; unknown keys go to
// Extra. It returns an error wrapping [ErrSyntax] for malformed input.
func (f *SandboxFilesystem) UnmarshalJSON(data []byte) error {
	type plain SandboxFilesystem
	var v plain
	extra, err := jsonobj.Unmarshal(data, &v)
	if err != nil {
		return fmt.Errorf("%w: sandbox.filesystem: %w", ErrSyntax, err)
	}
	v.Extra = extra
	*f = SandboxFilesystem(v)
	return nil
}

// MarshalJSON encodes n with sorted keys, Extra included.
func (n SandboxNetwork) MarshalJSON() ([]byte, error) {
	type plain SandboxNetwork
	return jsonobj.Marshal((*plain)(&n), n.Extra)
}

// UnmarshalJSON decodes a sandbox.network object; unknown keys go to
// Extra. It returns an error wrapping [ErrSyntax] for malformed input.
func (n *SandboxNetwork) UnmarshalJSON(data []byte) error {
	type plain SandboxNetwork
	var v plain
	extra, err := jsonobj.Unmarshal(data, &v)
	if err != nil {
		return fmt.Errorf("%w: sandbox.network: %w", ErrSyntax, err)
	}
	v.Extra = extra
	*n = SandboxNetwork(v)
	return nil
}

// validate reports problems with s at path at.
func (s *Sandbox) validate(ps *problems, at string) {
	if s == nil {
		return
	}
	checkExtra(ps, at, s.Extra, jsonobj.Keys[Sandbox](), nil)
	if s.Filesystem != nil {
		checkExtra(ps, field(at, "filesystem"), s.Filesystem.Extra, jsonobj.Keys[SandboxFilesystem](), nil)
	}
	if s.Network != nil {
		checkExtra(ps, field(at, "network"), s.Network.Extra, jsonobj.Keys[SandboxNetwork](), nil)
	}
}
