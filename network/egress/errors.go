package egress

import "errors"

// Errors of this package. Match them with errors.Is.
var (
	// ErrInvalidOption is returned by [New] and [InspectionPolicy] for an
	// argument that cannot be used.
	ErrInvalidOption = errors.New("egress: invalid option")
	// ErrInvalidRules is returned by [Compile] and [CompileEmergency] for
	// policies that cannot be used.
	ErrInvalidRules = errors.New("egress: invalid rules")
	// ErrPolicyUnavailable is returned by [Decider.Decide] and
	// [Decider.Resolve] when a rule set is not loaded, is stale or is not the
	// kind its source stands for.
	ErrPolicyUnavailable = errors.New("egress: policy unavailable")
	// ErrIndeterminate is returned by [Decider.Decide] and [Decider.Resolve]
	// when the rules give no decision: a rule failed, two demands conflict or
	// a decision carries an obligation this package does not know. Of these,
	// [Decider.Explain] and [Decider.ExplainResolve] report conflicting
	// [ObligationTLS] demands as a refusal instead.
	ErrIndeterminate = errors.New("egress: no decision")
	// ErrUnsupported is returned by [Decider.Decide] for an operation of a
	// kind this package does not know, and by [Decider.Decide] and
	// [Decider.Resolve] for one without what a decision needs. It is also
	// returned by [Decider.ConnectOperation] and [RequestOperation].
	ErrUnsupported = errors.New("egress: unsupported operation")
	// ErrApprovals is returned by [Decider.Decide] when the approvals could
	// not be asked.
	ErrApprovals = errors.New("egress: approvals unavailable")
)
