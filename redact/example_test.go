package redact_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"

	"github.com/aurimasniekis/go-x/redact"
)

// Plug a Redactor into slog through HandlerOptions.ReplaceAttr. Values
// under sensitive keys are hidden, numbers under keys that only look
// sensitive stay, and credentials inside messages and errors are masked.
func Example() {
	r := redact.New()
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey && len(groups) == 0 {
				return slog.Attr{} // drop the time so the output is stable
			}
			return r.ReplaceAttr(groups, a)
		},
	}))

	log.Info("login",
		"user", "alice",
		"password", "correct-horse",
		"token_count", 3,
		"err", errors.New("callback https://example.com/cb?code=abc123&state=x"),
	)
	// Output:
	// level=INFO msg=login user=alice password=[REDACTED] token_count=3 err="callback https://example.com/cb?code=[REDACTED]&state=x"
}

// Wrap secrets loaded from configuration in a Secret: printing, logging or
// encoding the struct shows the placeholder, and Reveal returns the value
// where it is needed.
func ExampleSecret() {
	var cfg struct {
		User     string                `json:"user"`
		Password redact.Secret[string] `json:"password"`
	}
	_ = json.Unmarshal([]byte(`{"user":"app","password":"correct-horse"}`), &cfg)

	fmt.Printf("%+v\n", cfg)
	out, _ := json.Marshal(cfg)
	fmt.Println(string(out))
	fmt.Println(len(cfg.Password.Reveal()))
	// Output:
	// {User:app Password:[REDACTED]}
	// {"user":"app","password":"[REDACTED]"}
	// 13
}

// Text masks known credential formats in free text, such as error messages
// before they reach a log or an HTTP response.
func ExampleRedactor_Text() {
	r := redact.New()
	fmt.Println(r.Text("dial postgres://app:correct-horse@db.example.com/app: refused"))
	fmt.Println(r.Text("upstream said 401 for Authorization: Bearer abcdef123456"))
	fmt.Println(r.Text("retry after 3s, token_count=12"))
	// Output:
	// dial postgres://app:[REDACTED]@db.example.com/app: refused
	// upstream said 401 for Authorization: Bearer [REDACTED]
	// retry after 3s, token_count=12
}

// Register the secrets a program knows about, such as values from its
// configuration, and they are masked wherever they appear.
func ExampleRedactor_Add() {
	r := redact.New()
	r.Add("s3rv1ce-pa55")
	fmt.Println(r.Text("login as svc:s3rv1ce-pa55 failed"))
	// Output: login as svc:[REDACTED] failed
}

// IsSensitiveKey normalizes keys, so camelCase, kebab-case and dotted
// header names match the same rules.
func ExampleRedactor_IsSensitiveKey() {
	r := redact.New()
	for _, k := range []string{"clientSecret", "X-Api-Key", "http.request.headers.authorization", "status_code", "token_type"} {
		fmt.Println(k, r.IsSensitiveKey(k))
	}
	// Output:
	// clientSecret true
	// X-Api-Key true
	// http.request.headers.authorization true
	// status_code false
	// token_type false
}

// Add rules for your own data: a key fragment, an exact key and an allowed
// key that would otherwise match.
func ExampleNew() {
	r := redact.New(
		redact.WithKeys("vin"),
		redact.WithExactKeys("code"),
		redact.WithAllowedKeys("secret_name"),
	)
	for _, k := range []string{"car_vin", "oauth.code", "exit_code", "secret_name"} {
		fmt.Println(k, r.IsSensitiveKey(k))
	}
	// Output:
	// car_vin true
	// oauth.code true
	// exit_code false
	// secret_name false
}

// A pattern with a group named "secret" masks only that group, so the
// context around the value stays readable.
func ExampleWithPatterns() {
	r := redact.New(redact.WithPatterns(
		regexp.MustCompile(`\bvin=(?P<secret>[A-HJ-NPR-Z0-9]{17})\b`),
	))
	fmt.Println(r.Text("registered vin=1HGCM82633A004352 for alice"))
	// Output: registered vin=[REDACTED] for alice
}

// Token prefixes mask your own credential formats and keep the prefix, so
// the log still says which kind of token it was.
func ExampleWithTokenPrefixes() {
	r := redact.New(redact.WithTokenPrefixes("acme_live_"))
	fmt.Println(r.Text("rejected key acme_live_4f9a1c2e7b3d8e6f0a5b"))
	// Output: rejected key acme_live_[REDACTED]
}
