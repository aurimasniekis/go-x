package redact

import (
	"cmp"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Redactor hides secrets in log attributes and free text. It combines three
// kinds of rules:
//
//   - sensitive keys: [Redactor.ReplaceAttr] replaces the value of an
//     attribute whose key, or one of whose groups, names a secret
//     ([Redactor.IsSensitiveKey]);
//   - value patterns and token prefixes: [Redactor.Text] masks credentials
//     it recognizes in any text, such as "Bearer ...", "ghp_..." or
//     "?access_token=...";
//   - registered secrets: values added with [Redactor.Add] are masked
//     wherever they appear.
//
// Build one with [New]. The zero Redactor is ready to use and behaves like
// New() with no options. A Redactor is safe for concurrent use, including
// Add while other goroutines log; it must not be copied after first use.
type Redactor struct {
	once sync.Once
	cfg  *config

	mu      sync.RWMutex
	secrets []string // sorted longest first, no duplicates or empties
}

// config is the immutable rule set of a Redactor.
type config struct {
	keys, suffixes, exact, allowed, prefixes []string
	patterns                                 []*regexp.Regexp
	noDefaults                               bool

	exactSet, allowedSet map[string]bool
	rules                []rule   // defaults with pre-checks, then WithPatterns
	tokens               []string // non-empty prefixes, longest first, no duplicates
}

// New returns a Redactor with the default rules plus those added by opts
// (see [WithoutDefaults] to start from none).
func New(opts ...Option) *Redactor {
	r := &Redactor{}
	r.once.Do(func() { r.cfg = newConfig(opts) })
	return r
}

func (r *Redactor) config() *config {
	r.once.Do(func() { r.cfg = newConfig(nil) })
	return r.cfg
}

func newConfig(opts []Option) *config {
	c := &config{}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	if !c.noDefaults {
		c.keys = append(DefaultKeys(), c.keys...)
		c.suffixes = append(DefaultKeySuffixes(), c.suffixes...)
		c.exact = append(DefaultExactKeys(), c.exact...)
		c.rules = defaultRules()
		c.prefixes = append(DefaultTokenPrefixes(), c.prefixes...)
	}
	c.rules = append(c.rules, patternRules(c.patterns)...)
	c.keys = normalizeAll(c.keys)
	c.suffixes = normalizeAll(c.suffixes)
	c.exactSet = toSet(normalizeAll(c.exact))
	c.allowedSet = toSet(normalizeAll(c.allowed))
	c.tokens = slices.DeleteFunc(slices.Clone(c.prefixes), func(p string) bool { return p == "" })
	slices.SortStableFunc(c.tokens, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	c.tokens = slices.Compact(c.tokens)
	return c
}

// patternRules turns the patterns of WithPatterns into rules. A pattern with
// the expression of a built-in one (from DefaultPatterns) gets the whole
// built-in rule, its pre-check and end function included, so that
// WithoutDefaults with WithPatterns(DefaultPatterns()...) masks exactly what
// the defaults mask. Nil patterns are dropped.
func patternRules(patterns []*regexp.Regexp) []rule {
	if len(patterns) == 0 {
		return nil
	}
	var builtin map[string]rule
	out := make([]rule, 0, len(patterns))
	for _, re := range patterns {
		if re == nil {
			continue
		}
		if builtin == nil {
			defaults := defaultRules()
			builtin = make(map[string]rule, len(defaults))
			for _, ru := range defaults {
				builtin[ru.re.String()] = ru
			}
		}
		if ru, ok := builtin[re.String()]; ok {
			out = append(out, ru)
			continue
		}
		out = append(out, rule{re: re})
	}
	return out
}

func normalizeAll(keys []string) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if n := normalize(k); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func toSet(keys []string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

// minTokenBody is how many token characters must follow a prefix.
const minTokenBody = 16

// maskTokens masks the body of every token that starts with one of
// prefixes (longest first), keeping the prefix. A prefix that starts with
// a word character must not follow one, like \b in a regular expression.
// When several prefixes match at one position, the longest is kept.
func maskTokens(prefixes []string, s string) string {
	var spans [][2]int
	starts := map[int]bool{}
	for _, p := range prefixes {
		for i := 0; ; {
			j := strings.Index(s[i:], p)
			if j < 0 {
				break
			}
			start := i + j
			i = start + 1
			if isWordByte(p[0]) && start > 0 && isWordByte(s[start-1]) || starts[start] {
				continue
			}
			end := start + len(p)
			for end < len(s) && isTokenByte(s[end]) {
				end++
			}
			if end-start-len(p) >= minTokenBody {
				spans = append(spans, [2]int{start + len(p), end})
				starts[start] = true
				i = end
			}
		}
	}
	return maskSpans(s, spans)
}

// fold lowercases s for the pre-checks of defaultRules the way (?i) in a
// regular expression folds case: ASCII letters, plus the Kelvin sign and the
// long s, which fold to the ASCII 'k' and 's'. Other characters are kept, so
// a pre-check never rejects text its pattern would match.
func fold(s string) string {
	const (
		kelvin = 0x212A
		longS  = 0x017F
	)
	return strings.Map(func(c rune) rune {
		switch {
		case 'A' <= c && c <= 'Z':
			return c + 'a' - 'A'
		case c == kelvin:
			return 'k'
		case c == longS:
			return 's'
		default:
			return c
		}
	}, s)
}

func isTokenByte(c byte) bool { return isWordByte(c) || c == '-' || c == '.' }

// Add registers secret values, such as passwords and API keys read from
// configuration, so that [Redactor.Text] and [Redactor.ReplaceAttr] mask
// them wherever they appear. Empty values and values already added are
// ignored. Matching is exact and case-sensitive; a very short value masks
// every occurrence of it, so register only real secrets.
func (r *Redactor) Add(secrets ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range secrets {
		if s != "" && !slices.Contains(r.secrets, s) {
			r.secrets = append(r.secrets, s)
		}
	}
	slices.SortStableFunc(r.secrets, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
}

// Text returns s with secrets masked: first every registered secret
// ([Redactor.Add]), then every value pattern in order ([DefaultPatterns],
// then [WithPatterns]), then every token after a known prefix
// ([WithTokenPrefixes]). Each masked span becomes [Redacted]; overlapping
// registered secrets become one [Redacted]. Text never fails; text without
// secrets is returned unchanged.
func (r *Redactor) Text(s string) string {
	if s == "" {
		return s
	}
	c := r.config()
	s = r.maskSecrets(s)
	lower := fold(s)
	for _, ru := range c.rules {
		if ru.need != nil && !ru.need(lower) {
			continue
		}
		if masked := maskPattern(ru, s); masked != s {
			s = masked
			lower = fold(s)
		}
	}
	return maskTokens(c.tokens, s)
}

// maskSecrets replaces every occurrence of every registered secret. It
// collects all occurrences in s first (overlapping ones included) and masks
// their union, so the result never contains a secret that s contained, and
// a mask never splits a secret into visible pieces.
func (r *Redactor) maskSecrets(s string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var spans [][2]int
	for _, sec := range r.secrets {
		for i := 0; i+len(sec) <= len(s); {
			j := strings.Index(s[i:], sec)
			if j < 0 {
				break
			}
			spans = append(spans, [2]int{i + j, i + j + len(sec)})
			i += j + 1
		}
	}
	return maskSpans(s, spans)
}

// maskPattern masks the "secret" groups of every match of re, or the whole
// match when re has no such group or none of them took part.
func maskPattern(ru rule, s string) string {
	if ru.end != nil {
		return maskEnded(ru, s)
	}
	re := ru.re
	names := re.SubexpNames()
	var spans [][2]int
	for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
		found := false
		for g, name := range names {
			if name == "secret" && m[2*g] >= 0 {
				found = true
				if m[2*g+1] > m[2*g] {
					spans = append(spans, [2]int{m[2*g], m[2*g+1]})
				}
			}
		}
		if !found {
			spans = append(spans, [2]int{m[0], m[1]})
		}
	}
	return maskSpans(s, spans)
}

// maskEnded masks the matches of a rule whose secret ends are refined by
// ru.end. Its patterns match only the start of a value (each default rule
// with an end has one "secret" group, taking part in every match), and the
// search resumes at the refined end, so no value is searched twice and the
// pass stays linear in len(s) however many values a line holds.
func maskEnded(ru rule, s string) string {
	re := ru.re
	names := re.SubexpNames()
	var spans [][2]int
	for pos := 0; pos < len(s); {
		m := re.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			break
		}
		for i := range m {
			if m[i] >= 0 {
				m[i] += pos
			}
		}
		next := max(m[1], pos+1)
		found := false
		for g, name := range names {
			if name != "secret" || m[2*g] < 0 {
				continue
			}
			stop := ru.end(s, m[2*g], m[2*g+1], m)
			if stop > m[2*g] {
				spans = append(spans, [2]int{m[2*g], stop})
			}
			// A skipped value (stop == start) is searched again: it may hold the
			// next match itself.
			next = max(stop, pos+1)
			found = true
			break
		}
		if !found {
			spans = append(spans, [2]int{m[0], m[1]})
		}
		pos = next
	}
	return maskSpans(s, spans)
}

// maskSpans replaces the union of spans in s with one Redacted per
// contiguous or overlapping run.
func maskSpans(s string, spans [][2]int) string {
	if len(spans) == 0 {
		return s
	}
	slices.SortFunc(spans, func(a, b [2]int) int { return cmp.Compare(a[0], b[0]) })
	var b strings.Builder
	b.Grow(len(s))
	pos := 0
	for i := 0; i < len(spans); {
		start, end := spans[i][0], spans[i][1]
		for i++; i < len(spans) && spans[i][0] <= end; i++ {
			end = max(end, spans[i][1])
		}
		b.WriteString(s[pos:start])
		b.WriteString(Redacted)
		pos = end
	}
	b.WriteString(s[pos:])
	return b.String()
}

// IsSensitiveKey reports whether an attribute, field or header name names a
// secret. Keys are normalized first: ASCII letters are lowercased,
// camelCase boundaries become '_' ("clientSecret" becomes "client_secret",
// "APIKey" becomes "api_key"), and '-', '.' and spaces become '_', except
// that exact and allowed keys are also compared with the last
// dot-separated segment alone. Then the first rule that applies decides:
//
//  1. an allowed key ([WithAllowedKeys]) is not sensitive;
//  2. an exact key ([DefaultExactKeys], [WithExactKeys]) is sensitive;
//  3. a key ending in a suffix ([DefaultKeySuffixes], [WithKeySuffixes])
//     is sensitive;
//  4. a key containing a fragment ([DefaultKeys], [WithKeys]) is
//     sensitive.
func (r *Redactor) IsSensitiveKey(key string) bool {
	return r.config().match(key) != matchNone
}

type match int

const (
	matchNone  match = iota
	matchLoose       // suffix or fragment: numbers and booleans stay visible
	matchExact       // exact key: every value is hidden
)

func (c *config) match(key string) match {
	full := normalize(key)
	if full == "" {
		return matchNone
	}
	last := full
	if _, after, ok := strings.CutLast(full, "."); ok {
		last = after
	}
	if c.allowedSet[full] || c.allowedSet[last] {
		return matchNone
	}
	if c.exactSet[full] || c.exactSet[last] {
		return matchExact
	}
	flat := strings.ReplaceAll(full, ".", "_")
	for _, s := range c.suffixes {
		if flat == s || (strings.HasSuffix(flat, s) && flat[len(flat)-len(s)-1] == '_') {
			return matchLoose
		}
	}
	for _, k := range c.keys {
		if strings.Contains(flat, k) {
			return matchLoose
		}
	}
	return matchNone
}

// normalize lowercases ASCII letters, splits camelCase with '_', and turns
// '-', ' ' and '_' runs into one '_'. Dots are kept so the caller can take
// the last segment; leading and trailing separators are dropped.
func normalize(key string) string {
	var b strings.Builder
	b.Grow(len(key) + 4)
	sep := false // a '_' is pending
	for i := range len(key) {
		c := key[i]
		switch {
		case c == '-' || c == '_' || c == ' ':
			sep = true
			continue
		case c == '.':
			b.WriteByte('.')
			sep = false
			continue
		case isUpper(c):
			if i > 0 && (isLower(key[i-1]) || isDigit(key[i-1]) ||
				(isUpper(key[i-1]) && i+1 < len(key) && isLower(key[i+1]))) {
				sep = true
			}
			c += 'a' - 'A'
		}
		if sep && b.Len() > 0 && !strings.HasSuffix(b.String(), ".") {
			b.WriteByte('_')
		}
		sep = false
		b.WriteByte(c)
	}
	return b.String()
}

func isUpper(c byte) bool    { return 'A' <= c && c <= 'Z' }
func isLower(c byte) bool    { return 'a' <= c && c <= 'z' }
func isDigit(c byte) bool    { return '0' <= c && c <= '9' }
func isWordByte(c byte) bool { return isUpper(c) || isLower(c) || isDigit(c) || c == '_' }

// ReplaceAttr is a [slog.HandlerOptions] ReplaceAttr function:
//
//	h := slog.NewJSONHandler(w, &slog.HandlerOptions{ReplaceAttr: r.ReplaceAttr})
//
// It replaces the value of an attribute with [Redacted] when its key, or
// the name of any group it is in, is sensitive ([Redactor.IsSensitiveKey]).
// Under keys matched by a suffix or fragment, numbers, booleans, durations
// and times stay visible, so "token_count=3" is kept; under exact keys
// every value is hidden. Other string values, the log message, errors and
// other values are masked with [Redactor.Text]. Maps, structs, slices,
// arrays, pointers and []byte values are walked: an entry or field whose
// key is sensitive is hidden (struct fields by their JSON name and Go
// name), and strings, []byte values and errors inside are masked, down to
// a nesting depth of 8 (deeper containers are hidden). A value is replaced
// only when masking changed something, and then by map[string]any and
// []any copies; otherwise it keeps its own encoding. Walking calls no
// String, Format or Marshal method, only Error, and leaves values of types
// that marshal themselves (json.Marshaler, encoding.TextMarshaler, such as
// time.Time) and numbers as they are. A group attribute passed directly is
// processed attribute by attribute, with its key as a group name. The time,
// level and source attributes are passed through only when they hold what
// slog itself writes there (a time, a [slog.Level], a *[slog.Source]); a user
// attribute with one of those keys and another value is masked like any
// other. ReplaceAttr never
// removes an attribute.
func (r *Redactor) ReplaceAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 {
		switch a.Key {
		case slog.TimeKey:
			if a.Value.Kind() == slog.KindTime {
				return a
			}
		case slog.LevelKey:
			if _, ok := a.Value.Any().(slog.Level); ok && a.Value.Kind() == slog.KindAny {
				return a
			}
		case slog.SourceKey:
			if _, ok := a.Value.Any().(*slog.Source); ok && a.Value.Kind() == slog.KindAny {
				return a
			}
		case slog.MessageKey:
			if a.Value.Kind() == slog.KindString {
				return slog.String(a.Key, r.Text(a.Value.String()))
			}
		}
	}
	c := r.config()
	m := c.match(a.Key)
	for _, g := range groups {
		m = max(m, c.match(g))
	}
	v := a.Value.Resolve()
	if m != matchNone {
		if m == matchLoose && plain(v.Kind()) {
			return slog.Attr{Key: a.Key, Value: v}
		}
		return slog.String(a.Key, Redacted)
	}
	switch v.Kind() {
	case slog.KindString:
		return slog.String(a.Key, r.Text(v.String()))
	case slog.KindAny:
		if x := v.Any(); x != nil {
			if masked, changed := r.walkValue(c, reflect.ValueOf(x), 0); changed {
				return slog.Any(a.Key, masked)
			}
		}
	case slog.KindGroup:
		attrs := v.Group()
		out := make([]slog.Attr, len(attrs))
		inner := append(slices.Clone(groups), a.Key)
		for i, ga := range attrs {
			out[i] = r.ReplaceAttr(inner, ga)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(out...)}
	default:
	}
	return slog.Attr{Key: a.Key, Value: v}
}

// plain reports whether values of kind k are safe to show under a key that
// only looks sensitive: numbers, booleans, durations and times.
func plain(k slog.Kind) bool {
	switch k {
	case slog.KindInt64, slog.KindUint64, slog.KindFloat64, slog.KindBool,
		slog.KindDuration, slog.KindTime:
		return true
	default:
		return false
	}
}
