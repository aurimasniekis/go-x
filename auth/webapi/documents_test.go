package webapi_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/webapi"
)

func TestRequestsRedactSecrets(t *testing.T) {
	t.Parallel()
	const secret = "hunter2"
	tests := []struct {
		name    string
		request any
		secrets int
	}{
		{"login", webapi.LoginRequest{Username: "alice", Password: secret}, 1},
		{"second factor", webapi.SecondFactorRequest{Code: secret, RecoveryCode: secret}, 2},
		{"reauth", webapi.ReauthRequest{Password: secret, Code: secret, RecoveryCode: secret}, 3},
		{"change password", webapi.ChangePasswordRequest{CurrentPassword: secret, NewPassword: secret}, 2},
		{"code", webapi.CodeRequest{Code: secret}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var text, doc bytes.Buffer
			slog.New(slog.NewTextHandler(&text, nil)).Info("request", "body", tt.request)
			slog.New(slog.NewJSONHandler(&doc, nil)).Info("request", "body", tt.request)
			outputs := []string{
				fmt.Sprintf("%v", tt.request), fmt.Sprintf("%+v", tt.request), fmt.Sprintf("%#v", tt.request),
				fmt.Sprintf("%+v", &tt.request), fmt.Sprintf("%+v", struct{ Body any }{tt.request}),
				text.String(), doc.String(),
			}
			for _, out := range outputs {
				if strings.Contains(out, secret) {
					t.Errorf("secret in %q", out)
				}
			}
			if got := strings.Count(outputs[1], "[REDACTED]"); got != tt.secrets {
				t.Errorf("%q: %d redactions, want %d", outputs[1], got, tt.secrets)
			}
			// The body a client sends keeps the secrets.
			body, err := json.Marshal(tt.request)
			if err != nil || strings.Count(string(body), secret) != tt.secrets {
				t.Errorf("body %s (%v)", body, err)
			}
		})
	}
}
