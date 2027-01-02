package kubernetes

import (
	"errors"

	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

// The errors of this package. A refusal is an *isolation.RefusedError.
var (
	// ErrInvalidOption reports a bad argument or option of [New].
	ErrInvalidOption = errors.New("kubernetes: invalid option")
	// ErrInvalidLaunch reports an isolation.Launch that cannot be used.
	// Prepare returns it before it creates anything, or after it removed what
	// it had created.
	ErrInvalidLaunch = errors.New("kubernetes: invalid launch")
	// ErrExists reports that objects of this workload generation exist
	// already. Prepare returns it and leaves them as they are.
	ErrExists = errors.New("kubernetes: the workload generation exists")
	// ErrState reports a call that the state of an instance does not allow,
	// such as a second Start.
	ErrState = errors.New("kubernetes: not possible in this state")
	// ErrNoPorts reports that the range of the gateway has not enough free
	// target ports.
	ErrNoPorts = errors.New("kubernetes: no free target ports on the gateway")
	// ErrNoSignal is returned by [Network.Programmed] of a network that cannot
	// say whether its rules are in force; the probe then decides.
	ErrNoSignal = errors.New("kubernetes: the network gives no signal that the rules are in force")
	// ErrInvalidRules is returned by a [Network] for rules it cannot apply,
	// such as ones that name a Service port.
	ErrInvalidRules = errors.New("kubernetes: invalid rules")
	// ErrEvicted is returned by Wait for a workload whose Pod the cluster ended
	// from outside: an eviction, a preemption by the kubelet or the shutdown of
	// its node.
	ErrEvicted = errors.New("kubernetes: the Pod was evicted")
	// ErrCaller reports that code of the caller, such as a [Controller]
	// method, failed, panicked or did not return in time.
	ErrCaller = errors.New("kubernetes: a function of the caller failed")
	// ErrInvalidURL reports an API server address that cannot be used; it
	// matches [ErrInvalidOption] as well.
	ErrInvalidURL = kube.ErrInvalidURL
	// ErrTooLarge reports a response of the API server over the bound.
	ErrTooLarge = kube.ErrTooLarge
)

// What a cluster answers that cannot be worked with.
var (
	errService      = errors.New("kubernetes: the Service was not created as asked for")
	errNoAddress    = errors.New("kubernetes: a Service, Pod or node has no usable address")
	errNoGatewayPod = errors.New("kubernetes: no gateway Pod has an address")
	errCheckTimeout = errors.New("kubernetes: the check did not finish")
	errPanicked     = errors.New("kubernetes: panicked")
	errGoexit       = errors.New("kubernetes: ended its goroutine")
)

// APIError is an error answer of the API server: the request, the HTTP
// status, and the reason and message of the server. The message is untrusted
// text, shortened and on one line.
type APIError = kube.APIError
