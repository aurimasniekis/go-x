package redact_test

import (
	"fmt"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/redact"
)

// fake builds a token-shaped value at run time, so that no complete
// credential-looking literal appears in the source for secret scanners.
func fake(prefix string, n int) string {
	const chars = "aB3dE5gH7jK9mN1pQ2sT4vW6yZ8"
	var b strings.Builder
	b.WriteString(prefix)
	for i := range n {
		b.WriteByte(chars[i%len(chars)])
	}
	return b.String()
}

func TestTextPatterns(t *testing.T) {
	t.Parallel()
	// The recipe of docs/rules.md for getting the built-in rules back after
	// WithoutDefaults must mask exactly what the defaults mask.
	redactors := []struct {
		name string
		r    *redact.Redactor
	}{
		{"defaults", redact.New()},
		{"recipe", redact.New(
			redact.WithoutDefaults(),
			redact.WithKeys(redact.DefaultKeys()...),
			redact.WithPatterns(redact.DefaultPatterns()...),
			redact.WithTokenPrefixes(redact.DefaultTokenPrefixes()...),
		)},
	}
	jwt := "eyJ" + fake("", 20) + ".eyJ" + fake("", 30) + "." + fake("", 25)
	pem := "-----BEGIN RSA PRIVATE KEY-----\nMIIB" + fake("", 40) + "\n-----END RSA PRIVATE KEY-----"
	tests := []struct {
		name, in, want string
	}{
		{"bearer", "Authorization: Bearer " + fake("", 24), "Authorization: Bearer [REDACTED]"},
		{"bearer lower", "got bearer " + fake("", 10) + "== back", "got bearer [REDACTED] back"},
		{"basic", "Basic " + fake("", 12) + "==", "Basic [REDACTED]"},
		{"bearer short", "Bearer abc", "Bearer abc"},
		{"url userinfo", "dial postgres://app:" + fake("", 12) + "@db.example.com:5432/app failed", "dial postgres://app:[REDACTED]@db.example.com:5432/app failed"},
		{"url without password", "https://user@example.com/x", "https://user@example.com/x"},
		{"query token", "GET https://example.com/cb?state=ok&access_token=" + fake("", 20) + "&x=1", "GET https://example.com/cb?state=ok&access_token=[REDACTED]&x=1"},
		{"query code", "https://example.com/cb?code=" + fake("", 12) + "&state=s1", "https://example.com/cb?code=[REDACTED]&state=s1"},
		{"query sig", "https://example.com/blob?sv=2024&sig=" + fake("", 20), "https://example.com/blob?sv=2024&sig=[REDACTED]"},
		{"kv password", "connect failed: user=app password=" + fake("", 9) + " host=db", "connect failed: user=app password=[REDACTED] host=db"},
		{"kv client secret", "client_secret=" + fake("", 9), "client_secret=[REDACTED]"},
		{"kv dashed", "X-Amz-Signature=" + fake("", 30), "X-Amz-Signature=[REDACTED]"},
		{"kv camel", "apiKey=" + fake("", 9), "apiKey=[REDACTED]"},
		{"json field", `{"user":"a","password":"p\"q r","n":1}`, `{"user":"a","password":"[REDACTED]","n":1}`},
		{"json api key", `{"x_api_key" : "` + fake("", 10) + `"}`, `{"x_api_key" : "[REDACTED]"}`},
		{"jwt", "id " + jwt + " end", "id [REDACTED] end"},
		{"pem", "key:\n" + pem + "\nnext", "key:\n[REDACTED]\nnext"},
		{"pem truncated", "bad key -----BEGIN PRIVATE KEY-----\\nMIIE" + fake("", 30), "bad key [REDACTED]"},
		{"pem openssh", "-----BEGIN OPENSSH PRIVATE KEY-----\n" + fake("", 30) + "\n-----END OPENSSH PRIVATE KEY-----", "[REDACTED]"},
		{"token prefix github", "push with " + fake("ghp_", 36) + " failed", "push with ghp_[REDACTED] failed"},
		{"token prefix sk", "key " + fake("sk-", 40), "key sk-[REDACTED]"},
		{"token prefix long wins", fake("github_pat_", 30), "github_pat_[REDACTED]"},
		{"aws key id", "id AKIAABCDEFGH12345678 x", "id AKIA[REDACTED] x"},
		{"aws temporary key id", "id ASIAABCDEFGH12345678", "id ASIA[REDACTED]"},
		{"asia in a constant is kept", "ASIAPACIFIC_REGION_DEFAULT", "ASIAPACIFIC_REGION_DEFAULT"},
		{"akia too long is kept", "AKIAABCDEFGH123456789", "AKIAABCDEFGH123456789"},
		{"basic in prose kept", "Basic authentication failed", "Basic authentication failed"},
		{"basic long credential", "Basic " + fake("", 20), "Basic [REDACTED]"},
		{"kv double quoted", `login failed: password="hunter2 x" next`, `login failed: password="[REDACTED]" next`},
		{"kv single quoted", "password='hunter2 x' next", "password='[REDACTED]' next"},
		{"kv percent q", fmt.Sprintf("login failed: password=%q end", `a"b\c d`), `login failed: password="[REDACTED]" end`},
		{"kv empty quoted kept", `password="" next`, `password="" next`},
		{"url password with at", "postgres://u:p@ss@host/db", "postgres://u:[REDACTED]@host/db"},
		{"url password with at then text", "dial postgres://u:p@ss@host/db failed, mail a@b.c", "dial postgres://u:[REDACTED]@host/db failed, mail a@b.c"},
		{"header authorization", "Authorization: Token " + fake("", 12), "Authorization: Token [REDACTED]"},
		{"header authorization basic", "authorization: basic dXNlcjpwYXNz", "authorization: basic [REDACTED]"},
		{"header cookie", "GET /\r\nCookie: sid=abc; other=def\r\nHost: x", "GET /\r\nCookie: [REDACTED]\r\nHost: x"},
		{"header api key", "X-Api-Key: " + fake("", 10) + " next", "X-Api-Key: [REDACTED]"},
		{"token too short", "ghp_short", "ghp_short"},
		{"token inside word", "task" + fake("sk-", 20)[2:], "task" + fake("sk-", 20)[2:]},
		{"numeric kv kept", "token_count=3 status_code=200", "token_count=3 status_code=200"},
		{"prose kept", "the token expired; please sign in again", "the token expired; please sign in again"},
		{"code kv kept", "exit code=1", "exit code=1"},
		{"empty", "", ""},
		{"json authorization basic", `{"Authorization":"Basic dXNlcjpwYXNz"}`, `{"Authorization":"Basic [REDACTED]"}`},
		{"json authorization short bearer", `{"authorization": "Bearer abc"}`, `{"authorization": "Bearer [REDACTED]"}`},
		{"json cookie spaces", `{"Cookie":"a=b; c=d","x":1}`, `{"Cookie":"[REDACTED]","x":1}`},
		{"authorization equals", "authorization=Basic dXNlcjpwYXNz next", "authorization=Basic [REDACTED] next"},
		{"escaped quote json", `{"error":"password=\"hunter2\""}`, `{"error":"password=\"[REDACTED]\""}`},
		{"escaped quote token", `token=\"abcdef123\"`, `token=\"[REDACTED]\"`},
		{"double percent q", fmt.Sprintf("%q", fmt.Sprintf("password=%q", "hunter2")), `"password=\"[REDACTED]\""`},
		{"unterminated quoted", "line: password=\"abc def", "line: password=\"[REDACTED]"},
		{"unterminated escaped", `x password=\"abc def`, `x password=\"[REDACTED]`},
		{"escaped twice with quote", `password=\"a\\\"b\" next`, `password=\"[REDACTED]\" next`},
		{"escaped triple encoded", `password=\\\"hunter2\\\" next`, `password=\\\"[REDACTED]\\\" next`},
		{"escaped triple with quote", `password=\\\"a\\\\\\\"b\\\" next`, `password=\\\"[REDACTED]\\\" next`},
		{"two escaped values on a line", `password=\"a\" token=\"b\" end`, `password=\"[REDACTED]\" token=\"[REDACTED]\" end`},
		{"authorization spaced token", "authorization= abc123secret", "authorization= [REDACTED]"},
		{"authorization spaced equals", "authorization = abc123secret", "authorization = [REDACTED]"},
		{"escaped value ending in backslash", `password=\"ab\\\\\" next`, `password=\"[REDACTED]\" next`},
		{"escaped single quotes", `password=\'x y\' next`, `password=\'[REDACTED]\' next`},
		{"escaped empty value", `password=\"\" next=1`, `password=\"\" next=1`},
		{"escaped empty value twice", `password=\\\"\\\" next=1`, `password=\\\"\\\" next=1`},
		{"authorization equals space keeps next", "authorization= user=alice", "authorization= user=alice"},
		{"json header unterminated stops at newline", "{\"authorization\":\"Bearer abc\nuser=alice", "{\"authorization\":\"Bearer [REDACTED]\nuser=alice"},
		{"url password stops at quote", `{"url":"redis://u:pw@h","email":"a@b.c"}`, `{"url":"redis://u:[REDACTED]@h","email":"a@b.c"}`},
		{"aws id before underscore", "AKIAIOSFODNN7EXAMPLE_x", "AKIA[REDACTED]_x"},
		{"kelvin sign folds", "api" + string(rune(0x212A)) + "ey=" + fake("", 9), "api" + string(rune(0x212A)) + "ey=[REDACTED]"},
		{"long s folds", "pa" + string(rune(0x017F)) + "sword=" + fake("", 9), "pa" + string(rune(0x017F)) + "sword=[REDACTED]"},
		{"two prefixes one start", fake("sk_live_", 20), "sk_live_[REDACTED]"},
		{"token after token", fake("ghp_", 20) + " " + fake("ghp_", 20), "ghp_[REDACTED] ghp_[REDACTED]"},
		{"cookie spaced token", "cookie= sid=abcdef123456", "cookie= [REDACTED]"},
		{"set-cookie spaced equals", "set-cookie = session=abcdef; Path=/", "set-cookie = [REDACTED] Path=/"},
		{"cookie long s spaced", "Set-Coo" + string(rune(0x212A)) + "ie= sid=abcdef", "Set-Coo" + string(rune(0x212A)) + "ie= [REDACTED]"},
		{"authorization spaced keeps next with more", "authorization = user=alice next", "authorization = user=alice next"},
		{"authorization spaced then real value", "authorization= authorization=sekrit", "authorization= authorization=[REDACTED]"},
		{"pem without end masks the rest", "key -----BEGIN PRIVATE KEY-----\nMIIE" + fake("", 20) + "\nProc-Type: 4,ENCRYPTED\nnext", "key [REDACTED]"},
		{"pem encrypted headers", "-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,AB12\n\n" + fake("", 30) + "\n-----END RSA PRIVATE KEY-----\nnext", "[REDACTED]\nnext"},
		{"two pem blocks", pem + "\nbetween\n" + pem, "[REDACTED]\nbetween\n[REDACTED]"},
		{"escaped twice with quote then text", `password=\"a\\\"bsecret\" next`, `password=\"[REDACTED]\" next`},
		{"escaped single twice with quote", `password=\'it\\\'ssecret\' next`, `password=\'[REDACTED]\' next`},
		{"pem without end after a non-base64 line", "-----BEGIN PRIVATE KEY-----\nMIIE" + fake("", 20) + "\nnot base64!\n" + fake("", 20), "[REDACTED]"},
		{"escaped values on many lines", "password=\\\"a\\\"\ntoken=\\\"b c\nx", "password=\\\"[REDACTED]\\\"\ntoken=\\\"[REDACTED]\nx"},
	}
	for _, rc := range redactors {
		for _, tt := range tests {
			t.Run(rc.name+"/"+tt.name, func(t *testing.T) {
				t.Parallel()
				if got := rc.r.Text(tt.in); got != tt.want {
					t.Errorf("Text(%q)\n got %q\nwant %q", tt.in, got, tt.want)
				}
			})
		}
	}
}

// adversarial lists inputs that once made a rule rescan the rest of the line
// (or text) for every value: many values, or many unterminated ones, on one
// line.
func adversarial() map[string]string {
	return map[string]string{
		"escaped values":         `password=\"a\" `,
		"escaped unterminated":   `password=\"a `,
		"escaped single quotes":  `token=\'a\' `,
		"escaped deep":           `password=\\\"a\\\" `,
		"pem without end":        "-----BEGIN RSA " + "PRIVATE KEY-----x",
		"header spaced name=val": "authorization= a=b ",
		"cookie spaced":          "cookie= a=b ",
		"json header":            `"authorization":"x`,
		"quoted unterminated":    `password="a `,
		"json field":             `"password": "a`,
		"token prefixes":         fake("ghp_", 20) + " ",
	}
}

// TestTextLinearTime guards against rules that cost O(values × line length).
// It measures the CPU time (not wall-clock time, which inflates on a loaded
// machine) of Text over the same number of bytes in two shapes: one long line
// and many short ones. Linear work costs the same either way; a rule that is
// quadratic in the line length costs about 32 times more on the long line.
// The best of several runs is compared against a loose bound, and a noisy
// measurement is repeated before the test fails. The test runs alone, one
// subtest at a time, pinned to one thread (where the platform reports
// per-thread CPU time) with garbage collection paused, so that neither other
// tests nor collector work add to the measurement.
func TestTextLinearTime(t *testing.T) { //nolint:paralleltest // timed: must not compete with parallel tests
	const (
		short, long = 1 << 10, 32 << 10
		runs        = 5
		attempts    = 4
		maxRatio    = 6.0 // linear is about 1, quadratic about 32
	)
	// Measure on one pinned thread with the collector off: GC work and other
	// goroutines would otherwise add CPU time that has nothing to do with the
	// shape of the input, most visibly under -race on a busy CI machine.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	r := redact.New()
	best := func(in string, n int, d time.Duration) time.Duration {
		for range runs {
			runtime.GC() // outside the measurement, so none is due inside it
			start := cpuTime()
			for range n {
				_ = r.Text(in)
			}
			d = min(d, cpuTime()-start)
		}
		return d
	}
	for name, unit := range adversarial() {
		t.Run(name, func(t *testing.T) {
			runtime.LockOSThread() // per subtest: each runs in its own goroutine
			defer runtime.UnlockOSThread()
			shortIn := strings.Repeat(unit, short/len(unit))
			longIn := strings.Repeat(unit, long/len(unit))
			a, b := time.Duration(1<<63-1), time.Duration(1<<63-1)
			var ratio float64
			for range attempts {
				a, b = best(shortIn, long/short, a), best(longIn, 1, b)
				if ratio = float64(b) / float64(max(a, time.Microsecond)); ratio <= maxRatio {
					return
				}
			}
			t.Errorf("Text on %q: %d lines of %d bytes took %v CPU, one line of %d bytes took %v (%.1fx), want under %.0fx",
				unit, long/short, short, a, long, b, ratio, maxRatio)
		})
	}
}

func TestTextRegistered(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		secrets []string
		in      string
		want    string
	}{
		{"single", []string{"s3cr3t-value"}, "dial: s3cr3t-value rejected", "dial: [REDACTED] rejected"},
		{"every occurrence", []string{"abc123"}, "abc123/abc123", "[REDACTED]/[REDACTED]"},
		{"longest first", []string{"abc", "abcdef"}, "x abcdef y", "x [REDACTED] y"},
		{"overlapping", []string{"abcd", "cdef"}, "abcdef", "[REDACTED]"},
		{"self overlapping", []string{"]]"}, "]]]", "[REDACTED]"},
		{"empty ignored", []string{""}, "abc", "abc"},
		{"case sensitive", []string{"Secret1"}, "secret1", "secret1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := redact.New(redact.WithoutDefaults())
			r.Add(tt.secrets...)
			r.Add(tt.secrets...) // adding again changes nothing
			if got := r.Text(tt.in); got != tt.want {
				t.Errorf("Text(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestTextOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []redact.Option
		in   string
		want string
	}{
		{
			"named group keeps context",
			[]redact.Option{redact.WithPatterns(regexp.MustCompile(`vin=(?P<secret>[A-Z0-9]{17})`))},
			"car vin=1HGCM82633A004352 ok", "car vin=[REDACTED] ok",
		},
		{
			"two named groups",
			[]redact.Option{redact.WithPatterns(regexp.MustCompile(`(?P<secret>\d{4})-\d{4}-(?P<secret>\d{4})`))},
			"card 1234-5678-9012", "card [REDACTED]-5678-[REDACTED]",
		},
		{
			"whole match without group",
			[]redact.Option{redact.WithPatterns(regexp.MustCompile(`[a-z]+@example\.com`))},
			"mail alice@example.com now", "mail [REDACTED] now",
		},
		{
			"unmatched optional group masks whole match",
			[]redact.Option{redact.WithPatterns(regexp.MustCompile(`pin(?:=(?P<secret>\d+))?`))},
			"pin", "[REDACTED]",
		},
		{
			"nil pattern ignored",
			[]redact.Option{redact.WithPatterns(nil), nil},
			"Bearer " + fake("", 10), "Bearer [REDACTED]",
		},
		{
			"custom token prefix",
			[]redact.Option{redact.WithTokenPrefixes("acme_", "", "-dash-")},
			"use " + fake("acme_", 20) + " and x" + fake("-dash-", 20), "use acme_[REDACTED] and x-dash-[REDACTED]",
		},
		{
			"without defaults",
			[]redact.Option{redact.WithoutDefaults()},
			"Bearer " + fake("", 10) + " " + fake("ghp_", 30), "Bearer " + fake("", 10) + " " + fake("ghp_", 30),
		},
		{
			"without defaults keeps given rules",
			[]redact.Option{redact.WithTokenPrefixes("acme_"), redact.WithoutDefaults()},
			fake("acme_", 20) + " " + fake("ghp_", 30), "acme_[REDACTED] " + fake("ghp_", 30),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := redact.New(tt.opts...).Text(tt.in); got != tt.want {
				t.Errorf("Text(%q)\n got %q\nwant %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestZeroRedactor(t *testing.T) {
	t.Parallel()
	var r redact.Redactor
	r.Add("zero-value-secret")
	in := "Bearer " + fake("", 12) + " zero-value-secret"
	if got, want := r.Text(in), "Bearer [REDACTED] [REDACTED]"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
	if !r.IsSensitiveKey("password") {
		t.Error("zero Redactor lacks default keys")
	}
}

func TestDefaultsAreCopies(t *testing.T) {
	t.Parallel()
	for _, get := range []func() []string{
		redact.DefaultKeys, redact.DefaultKeySuffixes, redact.DefaultExactKeys, redact.DefaultTokenPrefixes,
	} {
		a := get()
		a[0] = "changed"
		if get()[0] == "changed" {
			t.Error("default list shared between calls")
		}
	}
	if p, q := redact.DefaultPatterns(), redact.DefaultPatterns(); p[0] == q[0] {
		t.Error("default patterns shared between calls")
	}
}

// TestConcurrentAdd runs Add and Text together; run with -race.
func TestConcurrentAdd(t *testing.T) {
	t.Parallel()
	r := redact.New()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			s := fake("conc-", 10+i)
			r.Add(s)
			if got := r.Text("x " + s + " y"); strings.Contains(got, s) {
				t.Errorf("Text leaks %q: %q", s, got)
			}
		})
	}
	wg.Wait()
}
