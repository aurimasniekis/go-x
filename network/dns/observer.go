package dns

// Outcome says what the server did with a message or a connection.
type Outcome string

const (
	// OutcomeAnswered is a response with at least one address, or a truncated
	// one.
	OutcomeAnswered Outcome = "answered"
	// OutcomeNoData is a response saying the name exists without such a record.
	OutcomeNoData Outcome = "no_data"
	// OutcomeNameError is NXDOMAIN.
	OutcomeNameError Outcome = "name_error"
	// OutcomeRefused is a name or class the server does not serve.
	OutcomeRefused Outcome = "refused"
	// OutcomeFailed is SERVFAIL.
	OutcomeFailed Outcome = "failed"
	// OutcomeInvalid is a message that is not one acceptable query: dropped, or
	// answered with FORMERR, NOTIMP or BADVERS.
	OutcomeInvalid Outcome = "invalid"
	// OutcomeLimited is a query or a connection over a limit.
	OutcomeLimited Outcome = "limited"
)

// Event describes one message, or one connection that was not accepted.
type Event struct {
	// Query holds what is known: Local and Remote always, Name only if it was
	// valid, and Type only if the question was read.
	Query   Query
	Outcome Outcome
	// Truncated reports a UDP response sent without its records, so that the
	// client asks again over TCP.
	Truncated bool
	// Err says why the outcome is OutcomeFailed.
	Err error
}
