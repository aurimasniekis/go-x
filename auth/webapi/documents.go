package webapi

import (
	"fmt"
	"log/slog"

	"github.com/aurimasniekis/go-x/auth/rbac"
)

// The bodies of the requests the endpoints read. They are decoded strictly:
// Content-Type must be application/json, the body at most 64 KiB, and an
// unknown field or trailing data is refused.
//
// Those holding a password or a code redact it in slog and fmt output.
// Encoding them as JSON, as a client does, keeps it.

// LoginRequest is the body of POST /login. Both fields are required.
type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// LogValue implements slog.LogValuer: the password is redacted.
func (q LoginRequest) LogValue() slog.Value {
	return slog.GroupValue(slog.String("username", auditName(q.Username)), slog.String("password", redacted(q.Password)))
}

// Format implements fmt.Formatter: the password is redacted.
func (q LoginRequest) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "webapi.LoginRequest{Username:%q Password:%q}", auditName(q.Username), redacted(q.Password))
}

// SecondFactorRequest is the body of POST /login/2fa: exactly one of a TOTP
// code and a recovery code.
type SecondFactorRequest struct {
	Code         string `json:"code"`
	RecoveryCode string `json:"recovery_code"`
}

// LogValue implements slog.LogValuer: the codes are redacted.
func (q SecondFactorRequest) LogValue() slog.Value {
	return slog.GroupValue(slog.String("code", redacted(q.Code)), slog.String("recovery_code", redacted(q.RecoveryCode)))
}

// Format implements fmt.Formatter: the codes are redacted.
func (q SecondFactorRequest) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "webapi.SecondFactorRequest{Code:%q RecoveryCode:%q}", redacted(q.Code), redacted(q.RecoveryCode))
}

// ReauthRequest is the body of POST /reauth: the password, a TOTP or
// recovery code, or a password and a code.
type ReauthRequest struct {
	Password     string `json:"password"`
	Code         string `json:"code"`
	RecoveryCode string `json:"recovery_code"`
}

// LogValue implements slog.LogValuer: the password and codes are redacted.
func (q ReauthRequest) LogValue() slog.Value {
	return slog.GroupValue(slog.String("password", redacted(q.Password)), slog.String("code", redacted(q.Code)),
		slog.String("recovery_code", redacted(q.RecoveryCode)))
}

// Format implements fmt.Formatter: the password and codes are redacted.
func (q ReauthRequest) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "webapi.ReauthRequest{Password:%q Code:%q RecoveryCode:%q}",
		redacted(q.Password), redacted(q.Code), redacted(q.RecoveryCode))
}

// ChangePasswordRequest is the body of POST /password. CurrentPassword is
// needed when the account has a password.
type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// LogValue implements slog.LogValuer: both passwords are redacted.
func (q ChangePasswordRequest) LogValue() slog.Value {
	return slog.GroupValue(slog.String("current_password", redacted(q.CurrentPassword)),
		slog.String("new_password", redacted(q.NewPassword)))
}

// Format implements fmt.Formatter: both passwords are redacted.
func (q ChangePasswordRequest) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "webapi.ChangePasswordRequest{CurrentPassword:%q NewPassword:%q}",
		redacted(q.CurrentPassword), redacted(q.NewPassword))
}

// CodeRequest is the body of POST /2fa/confirm: the first TOTP code.
type CodeRequest struct {
	Code string `json:"code"`
}

// LogValue implements slog.LogValuer: the code is redacted.
func (q CodeRequest) LogValue() slog.Value {
	return slog.GroupValue(slog.String("code", redacted(q.Code)))
}

// Format implements fmt.Formatter: the code is redacted.
func (q CodeRequest) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "webapi.CodeRequest{Code:%q}", redacted(q.Code))
}

// IssueTokenRequest is the body of POST /tokens.
type IssueTokenRequest struct {
	// Name labels the token. Required.
	Name string `json:"name"`
	// Permissions requested; empty asks for everything the user holds.
	Permissions []rbac.Permission `json:"permissions,omitempty"`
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

// redacted stands in logs for a secret: empty when it is not set.
func redacted(secret string) string {
	if secret == "" {
		return ""
	}
	return "[REDACTED]"
}
