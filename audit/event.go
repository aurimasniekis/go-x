package audit

import (
	"net/netip"
	"time"
)

// Event is one audit record: who (Actor) did what (Action) to what
// (Target), how it ended (Outcome), when (Time), through which request
// (Meta), and any extra facts (Details).
//
// Event is plain data with no behavior of its own. Its JSON form (the
// struct tags) is the module's wire format: [SlogSink] writes the same
// keys, and storage layers may keep it as one document. A [Recorder] fills
// the blanks (ID, Time, Outcome, Actor, Meta) and checks the event before a
// [Sink] sees it; sinks store what they are given.
//
// Details values must encode as JSON. Treat an Event as a value: copying it
// is cheap, but the Details map is shared between copies.
type Event struct {
	// ID identifies the event. A Recorder sets a ULID when it is empty.
	ID string `json:"id,omitempty"`
	// Time is when the action happened, in UTC. A Recorder sets the
	// current time when it is zero and converts any other time to UTC.
	Time time.Time `json:"time,omitzero"`
	// Action names what was done, by convention "noun.verb" in lowercase,
	// such as "user.login" or "token.revoke". It is required and must not
	// contain spaces or control characters.
	Action string `json:"action"`
	// Outcome says how the action ended. A Recorder sets [OutcomeSuccess]
	// when it is empty.
	Outcome Outcome `json:"outcome,omitempty"`
	// Reason says why the action failed or was denied, in a few words or
	// a machine code such as "invalid_password". Never put secrets here.
	Reason string `json:"reason,omitempty"`
	// Actor is who did it. A Recorder takes the actor on the context when
	// it is zero (see [WithActor]).
	Actor Actor `json:"actor,omitzero"`
	// Target is what the action was done to. It may be zero, for example
	// for a sign-in.
	Target Target `json:"target,omitzero"`
	// Meta describes the request the action came from. A Recorder fills
	// its empty fields from the context (see [WithMeta]).
	Meta Meta `json:"meta,omitzero"`
	// Details holds extra facts as JSON-encodable values, such as the
	// changed fields of an update. Never put secrets or token values here.
	Details map[string]any `json:"details,omitempty"`
}

// Outcome says how an audited action ended.
type Outcome string

// Outcomes a [Recorder] accepts.
const (
	// OutcomeSuccess means the action was done.
	OutcomeSuccess Outcome = "success"
	// OutcomeFailure means the action was attempted and failed, for example
	// a wrong password or a store error.
	OutcomeFailure Outcome = "failure"
	// OutcomeDenied means the action was refused before it was attempted,
	// for example by an authorization check or a rate limit.
	OutcomeDenied Outcome = "denied"
)

// Valid reports whether o is one of [OutcomeSuccess], [OutcomeFailure] and
// [OutcomeDenied].
func (o Outcome) Valid() bool {
	switch o {
	case OutcomeSuccess, OutcomeFailure, OutcomeDenied:
		return true
	default:
		return false
	}
}

// Actor identifies who performed an action. Via, Run and Channel are
// optional string fields rather than a map, so an Actor stays comparable
// with ==. The zero Actor means "not
// known"; a [Recorder] replaces it with the context's actor, or with
// Actor{Kind: KindAnonymous}.
type Actor struct {
	// Kind says what sort of actor this is, such as [KindUser]. Any
	// lowercase word may be used.
	Kind string `json:"kind,omitempty"`
	// ID is the actor's stable identifier, such as a user ID.
	ID string `json:"id,omitempty"`
	// Name is a human-readable name, such as a user name. It may change
	// over time; ID should not.
	Name string `json:"name,omitempty"`
	// Via names how the actor reached the system when that differs from
	// the request channel in [Meta.Via], such as "oauth" or "api_key". It
	// is optional.
	Via string `json:"via,omitempty"`
	// Run identifies the run, session or job execution the actor acted
	// in, such as an agent run ID. It is optional.
	Run string `json:"run,omitempty"`
	// Channel names the conversation or channel the actor acted in, such
	// as a chat room. It is optional.
	Channel string `json:"channel,omitempty"`
}

// Actor kinds for [Actor.Kind]. Other kinds are allowed.
const (
	// KindAnonymous is an unauthenticated caller.
	KindAnonymous = "anonymous"
	// KindUser is a signed-in person.
	KindUser = "user"
	// KindToken is a caller authenticated with an API token.
	KindToken = "token"
	// KindService is another program acting under its own identity.
	KindService = "service"
	// KindSystem is the program itself, such as a scheduled job.
	KindSystem = "system"
)

// IsZero reports whether a has no fields set.
func (a Actor) IsZero() bool { return a == Actor{} }

// Target identifies what an action was done to.
type Target struct {
	// Kind is the type of the object, such as "user" or "project".
	Kind string `json:"kind,omitempty"`
	// ID is the object's stable identifier.
	ID string `json:"id,omitempty"`
	// Name is a human-readable name of the object.
	Name string `json:"name,omitempty"`
}

// IsZero reports whether t has no fields set.
func (t Target) IsZero() bool { return t == Target{} }

// Meta describes the request an action came from. Every field is optional.
type Meta struct {
	// RequestID identifies the request, such as an X-Request-Id value.
	RequestID string `json:"request_id,omitempty"`
	// CorrelationID ties together the work of several requests or jobs,
	// such as a trace ID or a job run ID.
	CorrelationID string `json:"correlation_id,omitempty"`
	// IP is the client's address. The zero Addr means unknown.
	IP netip.Addr `json:"ip,omitzero"`
	// UserAgent is the client's User-Agent header or program name.
	UserAgent string `json:"user_agent,omitempty"`
	// Via names the channel the request arrived through, such as "http",
	// "mcp", "cli" or "job".
	Via string `json:"via,omitempty"`
}

// IsZero reports whether m has no fields set.
func (m Meta) IsZero() bool { return m == Meta{} }

// merge returns m with its empty fields taken from base.
func (m Meta) merge(base Meta) Meta {
	if m.RequestID == "" {
		m.RequestID = base.RequestID
	}
	if m.CorrelationID == "" {
		m.CorrelationID = base.CorrelationID
	}
	if !m.IP.IsValid() {
		m.IP = base.IP
	}
	if m.UserAgent == "" {
		m.UserAgent = base.UserAgent
	}
	if m.Via == "" {
		m.Via = base.Via
	}
	return m
}
