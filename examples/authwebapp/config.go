package main

import (
	"fmt"

	"github.com/aurimasniekis/go-x/config"
)

// envPrefix gives every setting an environment variable: AUTHAPP_ADDR,
// AUTHAPP_OIDC_ISSUER, AUTHAPP_OIDC_CLIENT_SECRET and so on. A secret also
// has an _FILE variant that names a file holding the value.
const envPrefix = "AUTHAPP"

// Settings is the whole configuration of the app. Every field has a safe
// default or is optional; the SSO button appears only when the three OIDC
// values are set. Real values come from the environment or a YAML file and
// never from the repository.
type Settings struct {
	Addr      string        `yaml:"addr" default:"127.0.0.1:8080" desc:"Address to listen on."`
	PublicURL string        `yaml:"public_url" default:"http://localhost:8080" desc:"Public origin of the app, used for the origin check, cookies and the OIDC redirect URI."`
	Database  string        `yaml:"database" default:"data/authapp.db" desc:"Path of the SQLite database file."`
	SecretKey config.Secret `yaml:"secret_key" desc:"At least 32 characters; derives the keys that protect session, token and recovery code digests. Unset: a random key is made at start and every restart signs everyone out."`

	TrustedProxies string `yaml:"trusted_proxies" desc:"Comma-separated CIDRs of reverse proxies whose X-Forwarded-For is believed. Empty: the connection address is the client address."`

	OIDC struct {
		Name         string        `yaml:"name" default:"SSO" desc:"Label of the sign-in button."`
		Issuer       string        `yaml:"issuer" desc:"Issuer URL of the OIDC provider, for example https://idp.example.com."`
		ClientID     string        `yaml:"client_id" desc:"Client ID registered with the provider."`
		ClientSecret config.Secret `yaml:"client_secret" desc:"Client secret registered with the provider."`
		// DevInsecureNetwork lets the app talk to a provider over plain
		// HTTP and on private addresses. It exists for trying the example
		// against a provider on localhost; never set it in production.
		DevInsecureNetwork bool `yaml:"dev_insecure_network" desc:"Development only: allow an HTTP provider on a private address."`
	} `yaml:"oidc"`
}

// ssoEnabled reports whether a provider is fully configured.
func (s Settings) ssoEnabled() bool {
	return s.OIDC.Issuer != "" && s.OIDC.ClientID != "" && s.OIDC.ClientSecret.IsSet()
}

// loadSettings reads the YAML file at path (optional) and the environment.
// lookup is os.LookupEnv in main and a map in tests.
func loadSettings(path string, lookup func(string) (string, bool)) (Settings, error) {
	loaded, err := config.Load[Settings](config.Options{
		Path:         path,
		FileOptional: true,
		Prefix:       envPrefix,
		LookupEnv:    lookup,
	})
	if err != nil {
		return Settings{}, fmt.Errorf("load settings: %w", err)
	}
	return loaded.Config, nil
}
