package redact_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/redact"
)

func TestIsSensitiveKey(t *testing.T) {
	t.Parallel()
	r := redact.New()
	tests := []struct {
		key  string
		want bool
	}{
		{"password", true},
		{"Password", true},
		{"db_password_file", true},
		{"DB_PASSWORD", true},
		{"clientSecret", true},
		{"client-secret", true},
		{"APIKey", true},
		{"XApiKey", true},
		{"x-api-key", true},
		{"Authorization", true},
		{"Proxy-Authorization", true},
		{"http.request.headers.authorization", true},
		{"Set-Cookie", true},
		{"access_token", true},
		{"accessToken", true},
		{"token", true},
		{"basic_auth", true},
		{"otp", true},
		{"user.pin", true},
		{"code_verifier", true},
		{"webhook_signature", true},
		{"credentials", true},
		{"private_key", true},
		{"session_id", true},
		{"sessionId", true},
		{"dsn", true},
		{"DATABASE_URL", true},
		{"connection_string", true},
		{"signing_key", true},
		{"encryption_key", true},
		{"hmac_key", true},
		{"master_key", true},
		{"ssh_key", true},
		{"cache_key", false},
		{"primary_key", false},
		{"tokenizer", false},
		{"token_type", false},
		{"max_tokens", false},
		{"oauth", false},
		{"author", false},
		{"status_code", false},
		{"code", false},
		{"spin", false},
		{"user", false},
		{"", false},
		{"...", false},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			t.Parallel()
			if got := r.IsSensitiveKey(tt.key); got != tt.want {
				t.Errorf("IsSensitiveKey(%q) = %v, want %v", tt.key, got, tt.want)
			}
		})
	}
}

func TestKeyOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []redact.Option
		key  string
		want bool
	}{
		{"fragment", []redact.Option{redact.WithKeys("vin")}, "car_vin_number", true},
		{"fragment normalized", []redact.Option{redact.WithKeys("homeAddress")}, "user.home-address", true},
		{"suffix", []redact.Option{redact.WithKeySuffixes("email")}, "contactEmail", true},
		{"suffix needs boundary", []redact.Option{redact.WithKeySuffixes("email")}, "nomail", false},
		{"exact", []redact.Option{redact.WithExactKeys("code")}, "oauth.code", true},
		{"exact not suffix", []redact.Option{redact.WithExactKeys("code")}, "status_code", false},
		{"allowed wins", []redact.Option{redact.WithAllowedKeys("secret_name")}, "Secret-Name", false},
		{"allowed last segment", []redact.Option{redact.WithAllowedKeys("password_policy")}, "org.password_policy", false},
		{"allowed over exact", []redact.Option{redact.WithAllowedKeys("otp")}, "otp", false},
		{"without defaults", []redact.Option{redact.WithoutDefaults()}, "password", false},
		{"without defaults keeps given", []redact.Option{redact.WithoutDefaults(), redact.WithKeys("vin")}, "vin", true},
		{"empty option values", []redact.Option{redact.WithoutDefaults(), redact.WithKeys(""), redact.WithKeySuffixes("-")}, "anything", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := redact.New(tt.opts...).IsSensitiveKey(tt.key); got != tt.want {
				t.Errorf("IsSensitiveKey(%q) = %v, want %v", tt.key, got, tt.want)
			}
		})
	}
}
