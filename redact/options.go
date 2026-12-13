package redact

import (
	"regexp"
	"strings"
)

// Option configures a [Redactor] built by [New].
type Option func(*config)

// WithKeys adds key fragments: an attribute key that contains one of them
// anywhere is sensitive, so "password" also matches "db_password_file".
// Keys and fragments are compared after normalization (see
// [Redactor.IsSensitiveKey]). The defaults are [DefaultKeys].
func WithKeys(fragments ...string) Option {
	return func(c *config) { c.keys = append(c.keys, fragments...) }
}

// WithKeySuffixes adds key suffixes: an attribute key that equals one of
// them, or ends with "_" and one of them after normalization, is sensitive,
// so "token" matches "access_token" and "botToken" but not "tokenizer". The
// defaults are [DefaultKeySuffixes].
func WithKeySuffixes(suffixes ...string) Option {
	return func(c *config) { c.suffixes = append(c.suffixes, suffixes...) }
}

// WithExactKeys adds exact keys: an attribute key is sensitive when it, or
// its last dot-separated segment, equals one of them after normalization,
// so "code" matches "code" and "oauth.code" but not "status_code". Values
// under exact keys are hidden whatever their kind, numbers included. The
// defaults are [DefaultExactKeys].
func WithExactKeys(keys ...string) Option {
	return func(c *config) { c.exact = append(c.exact, keys...) }
}

// WithAllowedKeys adds keys that are never sensitive, whatever the other
// rules say: an attribute key is allowed when it, or its last dot-separated
// segment, equals one of them after normalization. Use it for names such as
// "token_type" or "secret_name" whose values are safe to log. Values under
// allowed keys are still scanned like free text by [Redactor.ReplaceAttr].
// There are no default allowed keys.
func WithAllowedKeys(keys ...string) Option {
	return func(c *config) { c.allowed = append(c.allowed, keys...) }
}

// WithPatterns adds value patterns that [Redactor.Text] masks in free text,
// after the defaults ([DefaultPatterns]) and in the order given. When a
// pattern has capture groups named "secret", only those groups are masked
// and the rest of the match is kept (so "token=(?P<secret>\S+)" keeps
// "token="); otherwise the whole match is masked. A pattern with the same
// expression as one of [DefaultPatterns] works exactly like that built-in
// rule, so WithoutDefaults with WithPatterns(DefaultPatterns()...) masks what
// the defaults mask. Nil patterns are ignored.
func WithPatterns(patterns ...*regexp.Regexp) Option {
	return func(c *config) { c.patterns = append(c.patterns, patterns...) }
}

// WithTokenPrefixes adds token prefixes: [Redactor.Text] masks a prefix
// followed by at least 16 token characters (letters, digits, '_', '-' and
// '.'), keeping the prefix so the kind of credential stays visible:
// "ghp_[REDACTED]". Prefixes are case-sensitive and must start at a word
// boundary when they begin with a letter, digit or '_'. Empty prefixes are
// ignored. The defaults are [DefaultTokenPrefixes].
func WithTokenPrefixes(prefixes ...string) Option {
	return func(c *config) { c.prefixes = append(c.prefixes, prefixes...) }
}

// WithoutDefaults drops every built-in rule: [DefaultKeys],
// [DefaultKeySuffixes], [DefaultExactKeys], [DefaultPatterns] and
// [DefaultTokenPrefixes]. Only the rules given by the other options apply,
// whatever their order.
func WithoutDefaults() Option {
	return func(c *config) { c.noDefaults = true }
}

// DefaultKeys returns the built-in key fragments (see [WithKeys]):
// password, passwd, passphrase, secret, credential, private_key,
// privatekey, api_key, apikey, access_key, authorization, cookie,
// session_id, sessionid, dsn, connection_string, database_url, signing_key,
// encryption_key, hmac_key, master_key, ssh_key, auth_header, bearer and
// card_number, refresh_tokens and access_tokens. Each
// call returns a new slice.
func DefaultKeys() []string {
	return []string{
		"password", "passwd", "passphrase", "secret", "credential",
		"private_key", "privatekey", "api_key", "apikey", "access_key",
		"authorization", "cookie",
		"session_id", "sessionid", "dsn", "connection_string", "database_url",
		"signing_key", "encryption_key", "hmac_key", "master_key", "ssh_key",
		"auth_header", "bearer", "card_number", "refresh_tokens", "access_tokens",
	}
}

// DefaultKeySuffixes returns the built-in key suffixes (see
// [WithKeySuffixes]): token, auth, otp, totp, pin, signature, kek, dek,
// recovery_code, recovery_codes, pwd, pw, cvv and ssn. Each call returns a new slice.
func DefaultKeySuffixes() []string {
	return []string{
		"token", "auth", "otp", "totp", "pin", "signature", "kek", "dek",
		"recovery_code", "recovery_codes", "pwd", "pw", "cvv", "ssn",
	}
}

// DefaultExactKeys returns the built-in exact keys (see [WithExactKeys]):
// otp, pin, jwt, code_verifier and client_assertion. They are exact so
// that numeric one-time codes and PINs are hidden too. Each call returns a
// new slice.
func DefaultExactKeys() []string {
	return []string{"otp", "pin", "jwt", "code_verifier", "client_assertion"}
}

// DefaultTokenPrefixes returns the built-in token prefixes (see
// [WithTokenPrefixes]): API keys and access tokens of common services
// (OpenAI-style "sk-", Stripe, GitHub, GitLab, Slack, Google API keys, Hugging Face, npm, PyPI, webhook signing secrets). Each
// call returns a new slice.
func DefaultTokenPrefixes() []string {
	return []string{
		"sk-", "sk_live_", "sk_test_", "rk_live_", "rk_test_",
		"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-",
		"xoxa-", "xoxb-", "xoxp-", "xoxr-", "xoxs-", "xapp-",
		"AIza", "hf_", "npm_", "pypi-", "whsec_",
	}
}

// DefaultPatterns returns the built-in value patterns (see [WithPatterns]),
// newly compiled on each call. In order, they mask:
//
//   - the credential after "Bearer" or "Basic" (at least 8 characters);
//   - URL userinfo passwords: "postgres://app:[REDACTED]@db";
//   - values of key=value pairs and URL query parameters whose name ends
//     in token, secret, password, passwd, passphrase, api_key, apikey,
//     access_key, private_key, credential(s), signature, code_verifier or
//     client_assertion ("access_token=[REDACTED]"), and of the query
//     parameters code, key, sig and pwd ("?code=[REDACTED]");
//   - JSON string fields with the same names:
//     "\"password\":\"[REDACTED]\"";
//   - JSON Web Tokens (three base64url parts, the first two starting
//     "eyJ");
//   - PEM private key blocks, whole, or from the BEGIN line to the end of
//     the text when the END line is missing.
//
// Values end at whitespace, '&', quotes, '<' and '>'. A quoted value ends at
// its closing quote, escaped at any depth (`password=\"x\"`); an unterminated
// quote masks to the end of the line. Two returned patterns match only the
// start of what they mask, and [Redactor.Text] finds the end in one linear
// scan: the pattern for escaped quotes matches the value up to its first
// backslash or quote, where Text ends it at the closing quote, and the PEM
// pattern matches the BEGIN line and the base64 body, where Text extends the
// block through its END line. [WithPatterns] recognizes the returned patterns
// by their expression and keeps this behavior, so they are meant to be
// passed back to it; used on their own, those two mask less.
func DefaultPatterns() []*regexp.Regexp {
	rules := defaultRules()
	out := make([]*regexp.Regexp, len(rules))
	for i, r := range rules {
		out[i] = r.re
	}
	return out
}

// rule is a value pattern with an optional cheap pre-check: need reports,
// given the lowercased text, whether re could match at all.
type rule struct {
	re   *regexp.Regexp
	need func(lower string) bool
	// end, when set, refines a match: given the text and the span of the
	// secret group, it returns where the secret really ends.
	end func(s string, start, stop int, m []int) int
}

// defaultRules returns the built-in patterns of DefaultPatterns with
// pre-checks that skip the regular expressions on text that cannot match.
func defaultRules() []rule {
	const (
		name  = `(?:[a-z0-9]+[_.-])*[a-z0-9]*?(?:token|secret|password|passwd|passphrase|api[_-]?key|access[_-]?key|private[_-]?key|credentials?|signature|code_verifier|client_assertion)`
		value = `\\*[^\s&"'<>\\][^\s&"'<>]*`
		// quoted covers key="v", key='v' and unterminated quotes (to the end
		// of the line). Escaped quotes, at any level, have their own rule.
		quoted = `"(?P<secret>(?:[^"\\\r\n]|\\.)+)"|'(?P<secret>[^'\r\n]+)'|"(?P<secret>(?:[^"\\\r\n]|\\.)+)|'(?P<secret>[^'\r\n]+)|(?P<secret>` + value + `)`
	)
	named := func(lower string) bool {
		return containsAny(lower, "token", "secret", "passw", "passphrase", "key", "credential", "signature", "code_verifier", "client_assertion")
	}
	return []rule{
		{
			// Header lines: the whole value, keeping a leading scheme word.
			regexp.MustCompile(`(?im)\b(?:proxy-authorization|authorization|set-cookie|cookie|x-api-key|x-auth-token)[ \t]*:[ \t]*(?:(?:bearer|basic|token|digest)[ \t]+)?(?P<secret>[^\r\n]+)`),
			func(l string) bool { return containsAny(l, "authorization", "cookie", "x-api-key", "x-auth-token") },
			nil,
		},
		{
			// The same headers with a quoted key (JSON) or '=': the value is the
			// rest of the quoted string, or one token.
			regexp.MustCompile(`(?i)\b(?:proxy-authorization|authorization|set-cookie|cookie|x-api-key|x-auth-token)(?:"[ \t]*[:=]|[ \t]*=)(?:[ \t]*"(?:\[")?(?:(?:bearer|basic|token|digest)[ \t]+)?(?P<secret>(?:[^"\\\[\r\n]|\\.)(?:[^"\\\r\n]|\\.)*)|[ \t]*(?:(?:bearer|basic|token|digest)[ \t]+)?(?P<secret>[^\s"\\,}\[\]][^\s"\\,}\]]*))`),
			func(l string) bool { return containsAny(l, "authorization", "cookie", "x-api-key", "x-auth-token") },
			skipSpacedAssignment,
		},
		{
			regexp.MustCompile(`(?i)\bbearer\s+(?P<secret>[A-Za-z0-9._~+/-]{8,}=*)`),
			func(l string) bool { return strings.Contains(l, "bearer") },
			nil,
		},
		{
			// Basic needs a padded or long credential, so prose such as
			// "Basic authentication" is kept.
			regexp.MustCompile(`(?i)\bbasic\s+(?P<secret>[A-Za-z0-9+/]{6,}={1,2}|[A-Za-z0-9+/]{16,})`),
			func(l string) bool { return strings.Contains(l, "basic") },
			nil,
		},
		{
			regexp.MustCompile(`\b(?:AKIA|ASIA)(?P<secret>[A-Z0-9]{16})(?:\b|_)`),
			func(l string) bool { return containsAny(l, "akia", "asia") },
			nil,
		},
		{
			regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s/?#@:]*:(?P<secret>[^\s/?#"'<>]+)@`),
			func(l string) bool { return strings.Contains(l, "://") },
			nil,
		},
		{
			regexp.MustCompile(`(?i)\b` + name + `=(?:` + quoted + `)`),
			func(l string) bool { return strings.Contains(l, "=") && named(l) },
			nil,
		},
		{
			// Escaped quotes at any depth (key=\"v\", key=\\\"v\\\"): the value
			// ends at the first quote preceded by exactly as many backslashes as
			// the opening one; deeper-escaped quotes belong to the value. The
			// pattern matches only the opening and the value up to its first
			// backslash or quote; end scans on to the closing quote or the end
			// of the line, so each value is read once.
			regexp.MustCompile(`(?i)\b` + name + `=(?P<esc>\\+)["'](?P<secret>[^\r\n"'\\]*)`),
			func(l string) bool { return strings.Contains(l, "=") && strings.Contains(l, "\\") && named(l) },
			escapedEnd,
		},
		{
			regexp.MustCompile(`(?i)[?&;](?:code|key|sig|pwd)=(?P<secret>` + value + `)`),
			func(l string) bool { return containsAny(l, "code=", "key=", "sig=", "pwd=") },
			nil,
		},
		{
			regexp.MustCompile(`(?i)"` + name + `"\s*:\s*"(?P<secret>(?:[^"\\]|\\.)+)"`),
			func(l string) bool { return strings.Contains(l, "\"") && named(l) },
			nil,
		},
		{
			regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`),
			func(l string) bool { return strings.Contains(l, "eyj") },
			nil,
		},
		{
			// The pattern matches the BEGIN line and the base64 body after it;
			// end extends the block to its END line, or to the end of the text
			// when there is none. Searching for the END line once per block, and
			// never again after a block without one, keeps the pass linear.
			regexp.MustCompile(`(?P<secret>-----BEGIN [A-Z0-9 ]*PRIVATE KEY[A-Z ]*-----[A-Za-z0-9+/=\s\\]*)`),
			func(l string) bool { return strings.Contains(l, "private key") },
			pemEnd(regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY[A-Z ]*-----`)),
		},
	}
}

// pemEnd returns the end function of the PEM rule: a block ends after the
// first END line (matched by endLine) that follows it, or at the end of the
// text.
func pemEnd(endLine *regexp.Regexp) func(s string, start, stop int, m []int) int {
	return func(s string, _, stop int, _ []int) int {
		if loc := endLine.FindStringIndex(s[stop:]); loc != nil {
			return stop + loc[1]
		}
		return len(s)
	}
}

// skipSpacedAssignment drops a header `key= value` match whose token is itself
// a name=value pair (`authorization= user=alice`): the next field is not the
// secret. It returns start, an empty span, then; otherwise stop. Cookie
// headers are never skipped: their secret has the name=value shape
// (`cookie= sid=abc`).
func skipSpacedAssignment(s string, start, stop int, m []int) int {
	if strings.Contains(s[m[0]:start], `"`) || strings.Contains(fold(s[m[0]:start]), "cookie") {
		return stop
	}
	eq := strings.IndexByte(s[m[0]:start], '=')
	if eq < 0 || m[0]+eq+1 >= start || (s[m[0]+eq+1] != ' ' && s[m[0]+eq+1] != '\t') {
		return stop
	}
	i := start
	for i < stop && (isWordByte(s[i]) || s[i] == '.' || s[i] == '-') {
		i++
	}
	if i > start && i+1 < stop && s[i] == '=' && s[i+1] != '=' {
		return start
	}
	return stop
}

// escapedEnd returns where an escaped-quoted value ends. The opening quote is
// preceded by n backslashes; at that depth a closing quote has n of them (plus
// any multiple of 2n+2 for literal backslashes ending the value), while a
// quote inside the value has 2n+1. m holds the submatch indexes: group 1 is
// the opening backslashes. A value without a closing quote runs to the end of
// the line.
func escapedEnd(s string, start, _ int, m []int) int {
	n := m[3] - m[2]
	q := s[start-1]
	run := 0
	i := start
	for ; i < len(s) && s[i] != '\n' && s[i] != '\r'; i++ {
		switch s[i] {
		case '\\':
			run++
		case q:
			if run%(2*n+2) == n {
				return i - n
			}
			run = 0
		default:
			run = 0
		}
	}
	return i
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
