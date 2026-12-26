// Package setup creates the first administrator of a new installation
// through a one-time token, so that whoever finds an unconfigured server
// first cannot take it over.
//
// The application implements [Users] on its user store and builds a [Setup]
// with [New]. At startup it calls [Setup.NewToken] and shows the token to
// the operator, for example by printing it on standard error: this package
// logs nothing. Keep it out of structured logs, where a redacting logger may
// hide it and log shipping may copy it. The
// operator sends the token back with the administrator's details, and
// [Setup.Complete] checks it and creates the account. [Setup.Required] says
// whether setup is still open.
//
// # One process
//
// Only the SHA-256 digest of the token is kept, in memory. A restart or a
// new call of [Setup.NewToken] makes a new token, and a token is only known
// to the process that made it. Several processes behind one address are not
// supported: run one while the installation has no user.
//
// # Errors
//
// [ErrDone] means a user exists and [ErrToken] that the token is wrong; the
// errors that carry them also carry an apperr code. A throttled request gets
// an apperr rate_limited error with RetryAfter. This package never puts the
// token in an error.
//
// # Concurrency and zero values
//
// A [Setup] is safe for concurrent use. The zero Setup returns
// [ErrInvalidOption] from every method: create one with [New].
package setup
