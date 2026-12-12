package settings

import (
	"log/slog"
	"strings"
)

// Auth is the credential a launch uses. Credentials go only to
// [Launch.SecretEnv], never into a file or onto a command line, and are
// never copied from another config directory (OAuth refresh tokens
// rotate, and macOS keeps logins in a Keychain entry per directory).
//
// At most one of OAuthToken, APIKey and AuthToken may be set
// ([ErrAuth]). The zero Auth sets nothing, so Claude Code falls back to
// a login stored in the config directory, if any. String, GoString and
// LogValue redact every value, so an Auth is safe to print and log.
type Auth struct {
	// OAuthToken is a long-lived token from `claude setup-token`, passed
	// as CLAUDE_CODE_OAUTH_TOKEN. --bare runs ignore it.
	OAuthToken string
	// APIKey is passed as ANTHROPIC_API_KEY. Interactive sessions ask once
	// before using it; -p runs use it directly.
	APIKey string
	// AuthToken is a bearer token, passed as ANTHROPIC_AUTH_TOKEN, for
	// example for a gateway at BaseURL.
	AuthToken string
	// BaseURL is the API origin, passed as ANTHROPIC_BASE_URL. It goes to
	// SecretEnv too, so that a gateway address is not persisted.
	BaseURL string
}

// String returns a description of a that names the set fields and
// redacts their values.
func (a Auth) String() string {
	var set []string
	for _, f := range a.fields() {
		if f.value != "" {
			set = append(set, f.field+":<redacted>")
		}
	}
	return "settings.Auth{" + strings.Join(set, " ") + "}"
}

// GoString is like String, so %#v redacts too.
func (a Auth) GoString() string { return a.String() }

// LogValue returns the names of the set fields, without their values.
func (a Auth) LogValue() slog.Value { return slog.StringValue(a.String()) }

// authField is one Auth field and its environment variable.
type authField struct {
	field, env, value string
	credential        bool
}

// fields lists a's fields in a fixed order.
func (a Auth) fields() []authField {
	return []authField{
		{"OAuthToken", "CLAUDE_CODE_OAUTH_TOKEN", a.OAuthToken, true},
		{"APIKey", "ANTHROPIC_API_KEY", a.APIKey, true},
		{"AuthToken", "ANTHROPIC_AUTH_TOKEN", a.AuthToken, true},
		{"BaseURL", "ANTHROPIC_BASE_URL", a.BaseURL, false},
	}
}

// empty reports whether a sets nothing.
func (a Auth) empty() bool { return a == Auth{} }

// env returns a's environment variables.
func (a Auth) env() map[string]string {
	var out map[string]string
	for _, f := range a.fields() {
		if f.value != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[f.env] = f.value
		}
	}
	return out
}

// validate reports problems with a at path at.
func (a Auth) validate(ps *problems, at string) {
	var creds []string
	for _, f := range a.fields() {
		if f.credential && f.value != "" {
			creds = append(creds, f.field)
		}
		if strings.ContainsRune(f.value, 0) {
			ps.addf(field(at, f.field), ErrInvalid, "value holds NUL")
		}
	}
	if len(creds) > 1 {
		ps.addf(at, ErrAuth, "%s are all set; set one", strings.Join(creds, ", "))
	}
}
