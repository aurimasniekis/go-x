package docker

import (
	"crypto/sha256"
	_ "embed" // the seccomp profile
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// The platform brings its own seccomp profile to every container of a
// workload, so that what a workload can do does not depend on the profile or
// the version of the engine.
//
// seccomp/default.json is the default profile of Docker, unchanged, as
// released in the Go module github.com/moby/profiles/seccomp (Apache-2.0, see
// seccomp/LICENSE). [seccompProfile] makes the one change. To take a newer
// release, copy its files and update the two constants.
const (
	seccompRelease = "github.com/moby/profiles/seccomp v0.3.0"
	seccompSHA256  = "6416b47770785a41ac59073cdc77d9fe98517df2799dc83ef207e622de3053f6"
)

//go:embed seccomp/default.json
var seccompSource []byte

// errnoNoSys is ENOSYS, which says that a system call does not exist.
const errnoNoSys = 38

// multiplexed is the system call through which 32-bit x86 programs can ask for
// sockets. Its arguments are in memory, where seccomp cannot look, so the
// default profile lets it open a socket of any family, vsock included.
const multiplexed = "socketcall"

// errSeccompChanged is a build whose copy of the profile is not the recorded one.
var errSeccompChanged = errors.New("docker: the seccomp profile is not that of")

// seccompProfile returns the profile as the platform passes it to the engine.
// Without socketcall32 the profile answers socketcall with ENOSYS, and
// otherwise it is Docker's default profile. That profile allows socket only
// for the families it lists, and vsock is not one of them.
func seccompProfile(socketcall32 bool) (string, error) {
	sum := sha256.Sum256(seccompSource)
	if hex.EncodeToString(sum[:]) != seccompSHA256 {
		return "", fmt.Errorf("%w %s", errSeccompChanged, seccompRelease)
	}
	var profile map[string]any
	if err := json.Unmarshal(seccompSource, &profile); err != nil {
		return "", fmt.Errorf("docker: seccomp profile: %w", err)
	}
	if !socketcall32 {
		rules, _ := profile["syscalls"].([]any)
		for _, r := range rules {
			rule, _ := r.(map[string]any)
			names, _ := rule["names"].([]any)
			rule["names"] = slices.DeleteFunc(names, func(n any) bool { return n == multiplexed })
		}
		profile["syscalls"] = append(rules, map[string]any{
			"names": []any{multiplexed}, "action": "SCMP_ACT_ERRNO", "errnoRet": errnoNoSys,
		})
	}
	content, err := json.Marshal(profile)
	if err != nil {
		return "", fmt.Errorf("docker: seccomp profile: %w", err)
	}
	return string(content), nil
}
