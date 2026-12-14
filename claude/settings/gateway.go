package settings

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
)

// gatewayCredentialSettings are settings.json keys that give Claude Code
// another credential or credential source. A profile with
// [Auth.GatewayOnly] must not set them.
func gatewayCredentialSettings() []string {
	return []string{
		"apiKeyHelper", "proxyAuthHelper", "awsCredentialExport", "awsAuthRefresh",
		"gcpAuthRefresh", "forceLoginMethod",
	}
}

// gatewayCredentialState are .claude.json keys that hold a login.
func gatewayCredentialState() []string {
	return []string{"primaryApiKey", "oauthAccount", "customApiKeyResponses"}
}

// gatewaySafeEnv are the CLAUDE_CODE_* variables a gateway profile may
// set: output, UI and behavior switches that carry no credential or
// endpoint. Every other CLAUDE_CODE_* variable is refused, because the
// family includes OAuth tokens, key and token file descriptors, other
// base URLs, proxies, client certificates and the switches to Bedrock,
// Vertex and Foundry.
func gatewaySafeEnv(name string) bool {
	return map[string]bool{
		"CLAUDE_CODE_AUTO_COMPACT_WINDOW":          true,
		"CLAUDE_CODE_DISABLE_1M_CONTEXT":           true,
		"CLAUDE_CODE_DISABLE_ADAPTIVE_THINKING":    true,
		"CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN":     true,
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY":          true,
		"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS":     true,
		"CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS":   true,
		"CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY":      true,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": true,
		"CLAUDE_CODE_DISABLE_TERMINAL_TITLE":       true,
		"CLAUDE_CODE_DISABLE_THINKING":             true,
		"CLAUDE_CODE_EFFORT_LEVEL":                 true,
		"CLAUDE_CODE_EXPERIMENTAL_CODE_MODE":       true,
		"CLAUDE_CODE_MAX_OUTPUT_TOKENS":            true,
		"CLAUDE_CODE_MAX_RETRIES":                  true,
		"CLAUDE_CODE_MAX_TOOL_USE_CONCURRENCY":     true,
		"CLAUDE_CODE_NO_FLICKER":                   true,
		"CLAUDE_CODE_SUBAGENT_MODEL":               true,
		"CLAUDE_CODE_TMPDIR":                       true,
	}[name]
}

// gatewayTransportEnv are the variables (upper-cased) that route Claude
// Code's traffic through a proxy or weaken its TLS checks: a proxy would
// see the token, and an extra CA lets someone impersonate the gateway.
func gatewayTransportEnv() []string {
	return []string{
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NODE_TLS_REJECT_UNAUTHORIZED",
		"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_OPTIONS",
	}
}

// gatewayRefusedEnv reports whether a gateway profile must not set the
// environment variable name: it would add a credential or another
// endpoint, or reroute the traffic.
func gatewayRefusedEnv(name string) bool {
	switch {
	case strings.HasPrefix(name, "ANTHROPIC_"):
		return true
	case strings.HasPrefix(name, "CLAUDE_CODE_"):
		return !gatewaySafeEnv(name)
	}
	return slices.Contains(gatewayTransportEnv(), strings.ToUpper(name))
}

// validateGateway reports problems with a gateway-only Auth at path at.
func (a Auth) validateGateway(ps *problems, at string) {
	if a.OAuthToken != "" {
		ps.addf(field(at, "OAuthToken"), ErrGateway, "a gateway-only profile carries no OAuth token")
	}
	if a.APIKey != "" {
		ps.addf(field(at, "APIKey"), ErrGateway, "a gateway-only profile carries no API key")
	}
	if a.AuthToken == "" {
		ps.addf(field(at, "AuthToken"), ErrGateway, "a gateway-only profile needs the gateway token")
	}
	u, err := url.Parse(a.BaseURL)
	switch {
	case a.BaseURL == "":
		ps.addf(field(at, "BaseURL"), ErrGateway, "a gateway-only profile needs the gateway's base URL")
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil:
		ps.addf(field(at, "BaseURL"), ErrGateway, "must be an http or https URL with a host and no credentials")
	}
	if strings.ContainsAny(a.AuthToken, "\r\n") {
		ps.addf(field(at, "AuthToken"), ErrGateway, "the token holds a line break")
	}
}

// validateGateway reports everything in p that would give a
// gateway-only launch another credential or endpoint.
func (p *Profile) validateGateway(ps *problems) {
	p.User.Settings.checkGateway(ps, "user.settings")
	if p.Project != nil {
		p.Project.Settings.checkGateway(ps, "project.settings")
		p.Project.LocalSettings.checkGateway(ps, "project.localSettings")
	}
	p.Session.checkGateway(ps, "session")
	checkGatewayEnv(ps, "env", p.Env)
	checkGatewayEnv(ps, "secretEnv", p.SecretEnv)
	for _, k := range gatewayCredentialState() {
		if _, set := p.State.Extra[k]; set {
			ps.addf(field("state", k), ErrGateway, "would give Claude Code a login next to the gateway")
		}
	}
}

// checkGateway reports credential keys and environment of s.
func (s *Settings) checkGateway(ps *problems, at string) {
	if s == nil {
		return
	}
	data, err := json.Marshal(s)
	if err != nil {
		return // reported by validation
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(data, &obj) != nil {
		return
	}
	for _, k := range gatewayCredentialSettings() {
		if _, set := obj[k]; set {
			ps.addf(field(at, k), ErrGateway, "would give Claude Code another credential next to the gateway")
		}
	}
	checkGatewayEnv(ps, field(at, "env"), s.Env)
}

// checkGatewayEnv reports the refused variables of env.
func checkGatewayEnv(ps *problems, at string, env map[string]string) {
	for _, k := range sortedKeys(env) {
		if gatewayRefusedEnv(k) {
			ps.addf(field(at, k), ErrGateway, "would give Claude Code another credential or endpoint, or reroute its traffic")
		}
	}
}
