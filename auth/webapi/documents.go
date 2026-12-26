package webapi

import "github.com/aurimasniekis/go-x/auth/rbac"

// The bodies of the requests the endpoints read. They are decoded strictly:
// Content-Type must be application/json, the body at most 64 KiB, and an
// unknown field or trailing data is refused.

// LoginRequest is the body of POST /login. Both fields are required.
type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// SecondFactorRequest is the body of POST /login/2fa: exactly one of a TOTP
// code and a recovery code.
type SecondFactorRequest struct {
	Code         string `json:"code"`
	RecoveryCode string `json:"recovery_code"`
}

// ReauthRequest is the body of POST /reauth: the password, a TOTP or
// recovery code, or a password and a code.
type ReauthRequest struct {
	Password     string `json:"password"`
	Code         string `json:"code"`
	RecoveryCode string `json:"recovery_code"`
}

// ChangePasswordRequest is the body of POST /password. CurrentPassword is
// needed when the account has a password.
type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// CodeRequest is the body of POST /2fa/confirm: the first TOTP code.
type CodeRequest struct {
	Code string `json:"code"`
}

// IssueTokenRequest is the body of POST /tokens.
type IssueTokenRequest struct {
	// Name labels the token. Required.
	Name string `json:"name"`
	// Permissions requested; empty asks for everything the user holds.
	Permissions []rbac.Permission `json:"permissions"`
	// ExpiresIn is the lifetime in seconds; zero is the default.
	ExpiresIn int64 `json:"expires_in"`
}

// LinkRequest is the optional body of POST /sso/{provider}/link.
type LinkRequest struct {
	// Next is the SPA path to return to; the next query parameter wins when
	// both are given.
	Next string `json:"next"`
}

// LinkStart is the response of POST /sso/{provider}/link.
type LinkStart struct {
	// URL is the provider's authorization URL; the browser navigates to it.
	URL string `json:"url"`
}

// IdentityList is the response of GET /identities.
type IdentityList struct {
	Identities []IdentityInfo `json:"identities"`
}

// RevokedSessions is the response of POST /logout/others.
type RevokedSessions struct {
	// Revoked is how many sessions the request ended.
	Revoked int64 `json:"revoked"`
}
