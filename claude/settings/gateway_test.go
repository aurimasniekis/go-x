package settings_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
)

func gatewayAuth() settings.Auth {
	return settings.Auth{GatewayOnly: true, BaseURL: "https://gateway.example", AuthToken: "child-token"}
}

func TestGatewayOnlyRenders(t *testing.T) {
	t.Parallel()
	p := settings.Profile{
		Auth: gatewayAuth(),
		Env:  map[string]string{"DISABLE_AUTOUPDATER": "1", "CLAUDE_CODE_DISABLE_THINKING": "1"},
		Session: &settings.Settings{
			Model: "opus",
			Env:   map[string]string{"CLAUDE_CODE_TMPDIR": "/tmp/x"},
		},
	}
	b, err := p.Render(settings.Layout{ConfigDir: "/srv/claude"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"ANTHROPIC_AUTH_TOKEN": "child-token", "ANTHROPIC_BASE_URL": "https://gateway.example"}
	if len(b.Launch.SecretEnv) != len(want) {
		t.Fatalf("SecretEnv %v", b.Launch.SecretEnv)
	}
	for k, v := range want {
		if b.Launch.SecretEnv[k] != v {
			t.Errorf("%s not set", k)
		}
	}
	if !slices.Contains(b.Launch.Unset, "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Error("inherited OAuth token is not unset")
	}
}

func TestGatewayOnlyRefuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		edit func(p *settings.Profile)
		path string
	}{
		{"api key", func(p *settings.Profile) { p.Auth.APIKey = "k" }, "auth.APIKey"},
		{"oauth token", func(p *settings.Profile) { p.Auth.OAuthToken = "t" }, "auth.OAuthToken"},
		{"no token", func(p *settings.Profile) { p.Auth.AuthToken = "" }, "auth.AuthToken"},
		{"no url", func(p *settings.Profile) { p.Auth.BaseURL = "" }, "auth.BaseURL"},
		{"ftp url", func(p *settings.Profile) { p.Auth.BaseURL = "ftp://gateway.example" }, "auth.BaseURL"},
		{"url with credentials", func(p *settings.Profile) { p.Auth.BaseURL = "https://u:p@gateway.example" }, "auth.BaseURL"},
		{"token with newline", func(p *settings.Profile) { p.Auth.AuthToken = "a\nb" }, "auth.AuthToken"},
		{"apiKeyHelper", func(p *settings.Profile) { p.User.Settings = &settings.Settings{APIKeyHelper: "get-key"} }, "user.settings.apiKeyHelper"},
		{"forceLoginMethod in extra", func(p *settings.Profile) {
			p.Session = mustParse(t, `{"forceLoginMethod":"console"}`)
		}, "session.forceLoginMethod"},
		{"cloud helper in project", func(p *settings.Profile) {
			p.Project = &settings.ProjectScope{LocalSettings: mustParse(t, `{"awsAuthRefresh":"x"}`)}
		}, "project.localSettings.awsAuthRefresh"},
		{"settings env base url", func(p *settings.Profile) {
			p.Session = &settings.Settings{Env: map[string]string{"ANTHROPIC_MODEL": "x"}}
		}, "session.env.ANTHROPIC_MODEL"},
		{"settings env bedrock", func(p *settings.Profile) {
			p.Session = &settings.Settings{Env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}}
		}, "session.env.CLAUDE_CODE_USE_BEDROCK"},
		{"env proxy any case", func(p *settings.Profile) { p.Env = map[string]string{"https_proxy": "http://p"} }, "env.https_proxy"},
		{"secret env tls", func(p *settings.Profile) { p.SecretEnv = settings.Secrets{"NODE_EXTRA_CA_CERTS": "/ca"} }, "secretEnv.NODE_EXTRA_CA_CERTS"},
		{"state login", func(p *settings.Profile) {
			p.State.Extra = map[string]json.RawMessage{"oauthAccount": json.RawMessage(`{}`)}
		}, "state.oauthAccount"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := settings.Profile{Auth: gatewayAuth()}
			tt.edit(&p)
			_, err := p.Render(settings.Layout{ConfigDir: "/srv/claude", WorkDir: "/srv/work"}, settings.AllowUnknown())
			if !errors.Is(err, settings.ErrGateway) {
				t.Fatalf("error %v, want ErrGateway", err)
			}
			found := false
			for _, pr := range settings.Problems(err) {
				if pr.Path == tt.path && errors.Is(pr, settings.ErrGateway) {
					found = true
				}
			}
			if !found {
				t.Errorf("no problem at %s: %v", tt.path, err)
			}
			if strings.Contains(err.Error(), "child-token") {
				t.Error("error leaks the token")
			}
		})
	}
}

func TestGatewayOnlyNUL(t *testing.T) {
	t.Parallel()
	p := settings.Profile{Auth: settings.Auth{GatewayOnly: true, BaseURL: "https://g.example", AuthToken: "a\x00b"}}
	if _, err := p.Render(settings.Layout{ConfigDir: "/srv/claude"}); !errors.Is(err, settings.ErrInvalid) {
		t.Fatalf("error %v", err)
	}
}

// Without GatewayOnly nothing changes: other credentials are only limited
// to one.
func TestNotGatewayOnlyAllowsHelpers(t *testing.T) {
	t.Parallel()
	p := settings.Profile{
		Auth: settings.Auth{AuthToken: "t", BaseURL: "https://g.example"},
		User: settings.Scope{Settings: &settings.Settings{APIKeyHelper: "get-key"}},
	}
	if _, err := p.Render(settings.Layout{ConfigDir: "/srv/claude"}); err != nil {
		t.Fatal(err)
	}
}

func mustParse(t *testing.T, s string) *settings.Settings {
	t.Helper()
	v, err := settings.ParseSettings([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v
}
