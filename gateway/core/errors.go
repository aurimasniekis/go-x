package gateway

import "errors"

var (
	// ErrInvalidOption is returned by [New], [HostList] and
	// [NewRouteClassifier], wrapped with the option or value that is wrong.
	ErrInvalidOption = errors.New("gateway: invalid option")

	// ErrBodyTooLarge is returned by [Operation.BodyDigest] for a body longer
	// than the limit.
	ErrBodyTooLarge = errors.New("gateway: request body too large")
)

// Failures that only reach the log or a caller inside the module.
var (
	errNoCertificates  = errors.New("gateway: no certificates configured")
	errNoCertificate   = errors.New("gateway: no certificate")
	errNoAddresses     = errors.New("gateway: resolve: no addresses")
	errNoAnswer        = errors.New("gateway: decider did not return")
	errResolverExit    = errors.New("gateway: resolver did not return")
	errResolverPanic   = errors.New("gateway: resolver panicked")
	errBodyFailed      = errors.New("gateway: reading the request body panicked or exited")
	errPanic           = errors.New("gateway: decider panicked")
	errStatus          = errors.New("gateway: unusable upstream status")
	errResponseSize    = errors.New("gateway: upstream response over the limit")
	errAltered         = errors.New("gateway: Credentials changed more than headers and query")
	errDigestTooLate   = errors.New("gateway: BodyDigest called after Decide returned")
	errReadBody        = errors.New("gateway: read request body")
	errHelloRead       = errors.New("gateway: ClientHello read")
	errHelloTooLarge   = errors.New("gateway: ClientHello too large")
	errHelloIncomplete = errors.New("gateway: ClientHello not read")
)

// The causes a flow's context is canceled with.
var (
	errDisconnected = errors.New("gateway: identity disconnected")
	errRevoked      = errors.New("gateway: no longer allowed")
	errExpired      = errors.New("gateway: identity expired")
	errShutdown     = errors.New("gateway: shutting down")
	errIdle         = errors.New("gateway: idle")
	errTimeout      = errors.New("gateway: decision timed out")
)
