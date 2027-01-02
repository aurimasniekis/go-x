package workload

import (
	"errors"
	"fmt"
	"strings"
)

// The errors of this package. A refusal of the platform is not one of them: it
// is an *isolation.RefusedError, which errors.As finds in the error, as the
// platform returned it.
var (
	// ErrInvalidOption reports an argument or option of [New], or of
	// [Runner.Sweep], that cannot be used.
	ErrInvalidOption = errors.New("workload: invalid option")
	// ErrInvalidSpec reports a [Spec] that cannot be used, such as one with an
	// unknown network or TLS mode.
	ErrInvalidSpec = errors.New("workload: invalid spec")
	// ErrWidens reports a [Spec] that asks for less isolation than the Runner
	// demands. It comes together with ErrInvalidSpec.
	ErrWidens = errors.New("workload: a spec cannot widen the isolation profile")
	// ErrUnsupported reports something that the platform cannot do. For a
	// [Spec] that asks for [NoNetwork] it comes together with ErrInvalidSpec;
	// [Workload.FollowLogs] returns it alone.
	ErrUnsupported = errors.New("workload: not supported")
	// ErrUnknownPolicy is for an [Access] to wrap when [Spec.Policies] holds a
	// name that it does not know. [Runner.Start] passes it on.
	ErrUnknownPolicy = errors.New("workload: unknown policy")
	// ErrInvalidGrant reports a [Grant] that cannot be used, such as one
	// without a way to revoke it.
	ErrInvalidGrant = errors.New("workload: invalid grant")
	// ErrRevoke reports that a grant could not be revoked, so it may still
	// work.
	ErrRevoke = errors.New("workload: the grant was not revoked")
)

// errEnded is what the platform gets when it asks for a token of a workload
// whose grant is being revoked.
var errEnded = errors.New("workload: the grant has ended")

// scrubbed is an error whose message held a secret. The secret is cut out. The
// cause still answers errors.Is, and is not to be had otherwise: it quotes the
// secret.
type scrubbed struct {
	message string
	cause   error
}

func (s *scrubbed) Error() string { return s.message }

// Is answers for the cause.
func (s *scrubbed) Is(target error) bool { return errors.Is(s.cause, target) }

// Format keeps fmt from reading the cause.
func (s *scrubbed) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, s.message) }

// scrub returns err, or a copy of its message without the secrets when it
// holds one.
func scrub(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	message, held := err.Error(), false
	for _, secret := range secrets {
		if secret != "" && strings.Contains(message, secret) {
			message, held = strings.ReplaceAll(message, secret, redacted), true
		}
	}
	if held {
		return &scrubbed{message, err}
	}
	return err
}
