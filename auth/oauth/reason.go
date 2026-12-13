package oauth

// reasonError is an error that is only a message, for validation failures
// that callers turn into protocol error descriptions.
type reasonError string

func (e reasonError) Error() string { return string(e) }
