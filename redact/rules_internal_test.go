package redact

import "testing"

// FuzzPrecheck checks that no pre-check of the default rules rejects text
// that its pattern matches.
func FuzzPrecheck(f *testing.F) {
	f.Add("Authorization: Bearer abcdefghij")
	f.Add("https://u:p@h/?code=x&access_token=y")
	f.Add(`{"client_secret":"x"}`)
	f.Add("-----BEGIN PRIVATE KEY-----")
	f.Add("eyJa.eyJb.c")
	rules := defaultRules()
	f.Fuzz(func(t *testing.T, s string) {
		lower := fold(s)
		for i, r := range rules {
			if !r.need(lower) && r.re.MatchString(s) {
				t.Errorf("rule %d: pre-check rejects %q, which its pattern matches", i, s)
			}
		}
	})
}
