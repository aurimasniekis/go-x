package approval

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"
)

// Defaults and limits of a [Requirement].
const (
	// DefaultDecideIn is how long a request stays pending.
	DefaultDecideIn = time.Hour
	// DefaultValidFor is how long an approval stays usable.
	DefaultValidFor = 15 * time.Minute
	// MaxSteps is the most steps a requirement may have.
	MaxSteps = 16
	// MaxCount is the most approvers one step may need.
	MaxCount = 100
	// MaxUses is the most uses one approval may have.
	MaxUses = 1000
)

// Limits on the text arguments of a request or vote.
const (
	maxNameBytes    = MaxIdentityBytes
	maxCommentBytes = 4 << 10
)

// Invalidation says when a change of policy ends an approval that was already
// given. Whatever the strategy, [Manager.Consume] also requires the votes to
// meet the current requirement. [Manager.Revoke] is separate from all of them.
type Invalidation string

// Invalidation strategies.
const (
	// Revalidate keeps an approval through policy changes as long as it meets
	// the current requirement. It is the default.
	Revalidate Invalidation = "revalidate"
	// InvalidateOnChange ends it when PolicyDigest differs.
	InvalidateOnChange Invalidation = "invalidate_on_change"
	// InvalidateOnAnyChange ends it when Revision differs.
	InvalidateOnAnyChange Invalidation = "invalidate_on_any_change"
	// InvalidateOnMaterialChange ends it when Permission or anything that
	// says who must approve, how long it lasts or how often it may be used
	// differs.
	InvalidateOnMaterialChange Invalidation = "invalidate_on_material_change"
)

// Step needs Count different approvers out of the group named Approvers.
// Steps run in order.
type Step struct {
	Approvers string `json:"approvers"`
	Count     int    `json:"count"`
}

// Requirement says what makes a request approved and what the approval allows.
// Durations are kept to the millisecond.
type Requirement struct {
	Steps    []Step
	DecideIn time.Duration // pending requests expire after this; default 1 hour
	ValidFor time.Duration // approved requests expire after this; default 15 minutes
	Uses     int           // default 1; more than 1 must be asked for
	Scope    string        // optional, such as a session ID; Consume must present the same

	// By default the requester and the executor of the operation cannot
	// approve it. Identifiers are compared as strings.
	AllowSelfApproval bool // lets the requester and the executor approve
	ExcludeOriginator bool // the originator cannot approve
	ExcludeOwner      bool // the owner cannot approve

	// DistinctApprovers counts one person once per request instead of once
	// per step.
	DistinctApprovers bool
	// MinGroups is the least number of differently named approver groups the
	// steps must have. A person who is in several groups can still vote for
	// each unless DistinctApprovers is set. 0 means no minimum.
	MinGroups int

	Invalidation Invalidation // default Revalidate
	// AlsoInvalidate are further strategies that apply too; none of them
	// includes another. The Manager puts the strictest of all in Invalidation,
	// in the order any change, change, material change, revalidate, and the
	// rest here.
	AlsoInvalidate []Invalidation
	Revision       string // revision of the policy set that asks
	PolicyDigest   string // digest of the policies that matter for this operation
	Permission     string // digest of what the policy permits besides the approval

	// AuditBestEffort lets a request, vote or use go ahead when its audit
	// event cannot be recorded. By default it is refused.
	AuditBestEffort bool
}

func validName(s string) bool { return len(s) <= maxNameBytes && utf8.ValidString(s) }

// normalize returns a copy of r with the defaults filled in.
func (r Requirement) normalize() (Requirement, error) {
	bad := func(msg string) (Requirement, error) {
		return Requirement{}, fmt.Errorf("%w: %s", ErrInvalidRequirement, msg)
	}
	if len(r.Steps) == 0 || len(r.Steps) > MaxSteps {
		return bad("needs 1 to " + strconv.Itoa(MaxSteps) + " steps")
	}
	for _, s := range r.Steps {
		if s.Approvers == "" || !validName(s.Approvers) {
			return bad("a step needs an approver group name")
		}
		if s.Count < 1 || s.Count > MaxCount {
			return bad("a step count must be 1 to " + strconv.Itoa(MaxCount))
		}
	}
	r.Steps = slices.Clone(r.Steps)
	for _, d := range []struct {
		v   *time.Duration
		def time.Duration
	}{{&r.DecideIn, DefaultDecideIn}, {&r.ValidFor, DefaultValidFor}} {
		if *d.v == 0 {
			*d.v = d.def
		}
		if *d.v < time.Millisecond {
			return bad("a duration must be at least 1ms")
		}
		*d.v = d.v.Truncate(time.Millisecond)
	}
	if r.Uses == 0 {
		r.Uses = 1
	}
	if r.Uses < 0 || r.Uses > MaxUses {
		return bad("uses must be 1 to " + strconv.Itoa(MaxUses))
	}
	for _, s := range []string{r.Scope, r.Revision, r.PolicyDigest, r.Permission} {
		if !validName(s) {
			return bad("a text field is too long or not valid UTF-8")
		}
	}
	groups := map[string]bool{}
	for _, s := range r.Steps {
		groups[s.Approvers] = true
	}
	if r.MinGroups < 0 || r.MinGroups > len(groups) {
		return bad("the steps have fewer approver groups than MinGroups")
	}
	for _, s := range r.strategies() {
		switch s {
		case "", Revalidate, InvalidateOnMaterialChange:
		case InvalidateOnChange:
			if r.PolicyDigest == "" {
				return bad("invalidate_on_change needs a PolicyDigest")
			}
		case InvalidateOnAnyChange:
			if r.Revision == "" {
				return bad("invalidate_on_any_change needs a Revision")
			}
		default:
			return bad("unknown invalidation strategy")
		}
	}
	r = r.withStrategies(r.strategies())
	return r, nil
}

// State is the state of a request. Only Approved can be consumed.
type State string

// States of a request.
const (
	Pending  State = "pending"
	Approved State = "approved"
	Rejected State = "rejected"
	Canceled State = "canceled" // by the requester, while pending
	Revoked  State = "revoked"  // by an approver after approval, or by an administrator
	Expired  State = "expired"
	Used     State = "used" // no uses left
	// Invalidated means a policy change ended it; see [Invalidation].
	Invalidated State = "invalidated"
)

// Resolver says whether actor belongs to the approver group of step. It is asked
// inside the decision, so a removed approver cannot decide. An error refuses.
// It is also asked by [Manager.Revoke]. It must be safe for concurrent use and
// may be called more than once for one decision.
type Resolver func(ctx context.Context, actor, approvers string, op Operation) (bool, error)

// Decision is one approver's vote.
type Decision struct {
	Step      int    // the step that was open, 1 for the first
	Approvers string // the group the vote was given for
	Actor     string
	Approve   bool
	Comment   string
	At        time.Time
}

// Request is a request for approval and what has happened to it.
type Request struct {
	ID          string
	Operation   Operation // numbers in Parameters are json.Number
	Digest      string    // [Operation.Digest]
	Requirement Requirement
	State       State
	Step        int // while pending, the step that takes votes, from 1; otherwise 0
	Decisions   []Decision
	UsesLeft    int
	CreatedAt   time.Time
	// ExpiresAt is the deadline for deciding while pending and for using once
	// approved. The request is expired from this instant on.
	ExpiresAt  time.Time
	ApprovedAt time.Time // zero if never approved
	ClosedAt   time.Time // when it was rejected, canceled, revoked, used up or expired
	Version    int64     // grows with every stored change
}

// JoinKey identifies requests for the same operation and scope. Stores use it
// to join a repeated request to the open one.
func (r Request) JoinKey() string {
	b, err := json.Marshal([]string{r.Digest, r.Requirement.Scope})
	if err != nil { // strings always encode
		panic(err)
	}
	return digestOf(b)
}

// Summary renders what an approver agrees to: [Operation.Summary] followed by
// the number of uses, how long the approval stays valid and its scope. It
// returns the errors of [Operation.Canonical].
func (r Request) Summary() (string, error) {
	s, err := r.Operation.Summary()
	if err != nil {
		return "", err
	}
	scope := encoder{printable: true}
	scope.text(r.Requirement.Scope)
	return s + fmt.Sprintf("uses: %d\nvalid for: %s\nscope: %s\n",
		r.Requirement.Uses, r.Requirement.ValidFor, scope.buf.String()), nil
}

// At returns r as it stands at now: a pending or approved request whose
// ExpiresAt has come is [Expired]. Stores keep the state without expiry;
// the [Manager] applies it on every read.
func (r Request) At(now time.Time) Request {
	if (r.State == Pending || r.State == Approved) && !now.Before(r.ExpiresAt) {
		r.State, r.Step, r.ClosedAt = Expired, 0, r.ExpiresAt
	}
	return r
}

// Vote is the input of [Manager.Decide].
type Vote struct {
	Actor   string // who decides; required
	Approve bool   // false rejects the request
	Comment string // optional, up to 4 KiB
	// Step is the step the actor saw, from 1. When it is set and the request
	// has moved on, Decide returns [ErrWrongStep]. Set it so that a repeated
	// call cannot count for a later step. 0 means whatever step is open.
	Step int
	// Version is the [Request].Version the actor saw. When it is set and the
	// request has changed since, Decide returns [ErrStaleVote]. Every stored
	// change raises the version, also another person's vote. 0 means any.
	Version int64
}

// Filter selects requests for [Manager.List]. Results are ordered by creation
// time, then ID.
type Filter struct {
	AllTenants bool   // list every tenant; otherwise only Tenant
	Tenant     string // exact tenant, "" being its own tenant
	Requester  string // "" for any
	State      State  // "" for any; expiry is applied
	Digest     string // "" for any
	After      string // ID of the last request of the previous page
	Limit      int    // default 100, at most 1000
}

// Change tells subscribers that a request was stored. It is a hint: read the
// request to learn its state.
type Change struct {
	ID     string
	Tenant string
	State  State
}
