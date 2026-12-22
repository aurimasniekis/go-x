package oauthclient

import (
	"errors"
	"fmt"
)

// Errors returned (wrapped) by this package; test with errors.Is.
var (
	// ErrNotConnected means the owner has no connected account.
	ErrNotConnected = errors.New("oauthclient: account not connected")
	// ErrReauthRequired means the provider refused the stored refresh token
	// (or there is none to use). No refresh is attempted again until a
	// successful [Manager.Callback] connects the account anew.
	ErrReauthRequired = errors.New("oauthclient: account must be connected again")
	// ErrInvalidState is returned for a callback whose state is missing,
	// unknown, already used, expired or belongs to another owner.
	ErrInvalidState = errors.New("oauthclient: invalid state")
	// ErrConflict is returned by [Store.Replace] when the stored record
	// changed or is gone, and by [Manager] when it keeps losing that race.
	ErrConflict = errors.New("oauthclient: conflicting change")
	// ErrRevoke means [Manager.Disconnect] removed the account locally but
	// could not revoke its token at the provider.
	ErrRevoke = errors.New("oauthclient: token revocation failed")
	// ErrInvalidOption is returned by the constructors and [Install] for a
	// missing argument or an option value outside its allowed set.
	ErrInvalidOption = errors.New("oauthclient: invalid option")
)

// TokenError is an error response of the provider's token or revocation
// endpoint. It never contains the response body, which may hold secrets.
type TokenError struct {
	// Op is "refresh", "exchange" or "revoke".
	Op string
	// StatusCode is the HTTP status of the response, 0 if unknown.
	StatusCode int
	// Code is the OAuth error code, such as "invalid_grant", if the
	// provider sent a well-formed one.
	Code string
}

// Error implements error.
func (e *TokenError) Error() string {
	s := fmt.Sprintf("oauthclient: %s: HTTP %d", e.Op, e.StatusCode)
	if e.Code != "" {
		s += " " + e.Code
	}
	return s
}

// AuthorizationError is returned by [Manager.Callback] when the provider
// redirected back without a usable code, for example because the user denied
// access. An existing connection is left as it was.
type AuthorizationError struct {
	// Code is the OAuth error code of the redirect, such as
	// "access_denied"; "invalid_response" when it carried neither a code nor
	// a well-formed error.
	Code string
}

// Error implements error.
func (e *AuthorizationError) Error() string { return "oauthclient: authorization failed: " + e.Code }

// errorCode returns s if it looks like an OAuth error code, else "". Codes
// come from outside and end up in errors, logs and stored state.
func errorCode(s string) string {
	if len(s) > 64 {
		return ""
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-' && r != '.' {
			return ""
		}
	}
	return s
}
