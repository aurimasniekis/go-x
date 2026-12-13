package sshkey_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/sshkey"
)

func hostLine(t *testing.T, host string) string {
	t.Helper()
	p, err := sshkey.Generate("")
	if err != nil {
		t.Fatal(err)
	}
	return host + " " + p.Authorized
}

func TestParseKnownHosts(t *testing.T) {
	t.Parallel()
	a, b := hostLine(t, "a.example"), hostLine(t, "b.example,10.0.0.1")
	tests := []struct {
		name      string
		text      string
		lim       sshkey.Limits
		wantHosts [][]string
		wantErr   error
	}{
		{name: "empty"},
		{name: "one", text: a, wantHosts: [][]string{{"a.example"}}},
		{name: "comments and blanks", text: "# c\n\n" + a + "\n  \n" + b + "\n", wantHosts: [][]string{{"a.example"}, {"b.example", "10.0.0.1"}}},
		{name: "crlf", text: a + "\r\n" + b + "\r\n", wantHosts: [][]string{{"a.example"}, {"b.example", "10.0.0.1"}}},
		{name: "revoked marker", text: "@revoked " + a, wantHosts: [][]string{{"a.example"}}},
		{name: "garbage line", text: a + "\nnot a host key", wantErr: sshkey.ErrKnownHosts},
		{name: "bad base64", text: "h ssh-ed25519 !!!!", wantErr: sshkey.ErrKnownHosts},
		{name: "too many lines default", text: strings.Repeat(a+"\n", sshkey.DefaultMaxLines+1), wantErr: sshkey.ErrLimit},
		{name: "exactly max lines default", text: strings.Repeat(a+"\n", sshkey.DefaultMaxLines), wantHosts: make([][]string, sshkey.DefaultMaxLines)},
		{name: "comments are free", text: strings.Repeat("# x\n", 100) + a, wantHosts: [][]string{{"a.example"}}},
		{name: "too many lines custom", text: a + "\n" + b, lim: sshkey.Limits{MaxLines: 1}, wantErr: sshkey.ErrLimit},
		{name: "too long default", text: strings.Repeat("#", sshkey.DefaultMaxBytes+1), wantErr: sshkey.ErrLimit},
		{name: "too long custom", text: a, lim: sshkey.Limits{MaxBytes: 10}, wantErr: sshkey.ErrLimit},
		{name: "unlimited lines", text: strings.Repeat(a+"\n", 50), lim: sshkey.Limits{MaxLines: -1}, wantHosts: make([][]string, 50)},
		{name: "unlimited bytes", text: strings.Repeat("#", sshkey.DefaultMaxBytes+1) + "\n" + a, lim: sshkey.Limits{MaxBytes: -1}, wantHosts: [][]string{{"a.example"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := sshkey.ParseKnownHosts(tc.text, tc.lim)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.wantHosts) {
				t.Fatalf("got %d entries, want %d", len(got), len(tc.wantHosts))
			}
			for i, w := range tc.wantHosts {
				if w != nil && fmt.Sprint(got[i].Hosts) != fmt.Sprint(w) {
					t.Errorf("entry %d hosts = %v, want %v", i, got[i].Hosts, w)
				}
			}
		})
	}
}

func TestParseKnownHostsErrorNamesLine(t *testing.T) {
	t.Parallel()
	_, err := sshkey.ParseKnownHosts("# c\nsecret-looking-text", sshkey.Limits{})
	if err == nil || !strings.Contains(err.Error(), "line 2") || strings.Contains(err.Error(), "secret-looking-text") {
		t.Errorf("err = %v; want line 2 without the text", err)
	}
}

func TestHostKeyLine(t *testing.T) {
	t.Parallel()
	in := "@cert-authority *.example " + hostLine(t, "x")[2:] + " a comment"
	keys, err := sshkey.ParseKnownHosts(in, sshkey.Limits{})
	if err != nil || len(keys) != 1 {
		t.Fatalf("%v, %v", keys, err)
	}
	if keys[0].Marker != "cert-authority" || keys[0].Comment != "a comment" {
		t.Errorf("entry = %+v", keys[0])
	}
	back, err := sshkey.ParseKnownHosts(keys[0].Line(), sshkey.Limits{})
	if err != nil || len(back) != 1 || back[0].Line() != keys[0].Line() {
		t.Errorf("round trip: %v, %v", back, err)
	}
	if got := (sshkey.HostKey{}).Line(); got != "" {
		t.Errorf("zero HostKey.Line() = %q", got)
	}
}

func TestHostKeyLineRejectsInjection(t *testing.T) {
	t.Parallel()
	keys, err := sshkey.ParseKnownHosts(hostLine(t, "ok.example"), sshkey.Limits{})
	if err != nil || len(keys) != 1 {
		t.Fatalf("%v, %v", keys, err)
	}
	good := keys[0]
	tests := map[string]func(h *sshkey.HostKey){
		"newline in host":    func(h *sshkey.HostKey) { h.Hosts = []string{"a.example\nevil.example"} },
		"space in host":      func(h *sshkey.HostKey) { h.Hosts = []string{"a.example evil.example"} },
		"comma in host":      func(h *sshkey.HostKey) { h.Hosts = []string{"a,b"} },
		"empty host":         func(h *sshkey.HostKey) { h.Hosts = []string{""} },
		"no hosts":           func(h *sshkey.HostKey) { h.Hosts = nil },
		"newline in comment": func(h *sshkey.HostKey) { h.Comment = "x\nevil.example ssh-ed25519 AAAA" },
		"bad marker":         func(h *sshkey.HostKey) { h.Marker = "cert-authority\nbad" },
		"unknown marker":     func(h *sshkey.HostKey) { h.Marker = "other" },
	}
	for name, mut := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := good
			mut(&h)
			if got := h.Line(); got != "" {
				t.Errorf("Line() = %q, want empty", got)
			}
		})
	}
	if good.Line() == "" {
		t.Error("valid entry formatted as empty")
	}
}

func TestKnownHostLineRejectsInjection(t *testing.T) {
	t.Parallel()
	keys, err := sshkey.ParseKnownHosts(hostLine(t, "ok.example"), sshkey.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"a.example\nevil.example", "a b", "a,b", "", "a\tb"} {
		if got := sshkey.KnownHostLine(addr, keys[0].Key); got != "" {
			t.Errorf("KnownHostLine(%q) = %q, want empty", addr, got)
		}
	}
}

func FuzzParseKnownHosts(f *testing.F) {
	p, err := sshkey.Generate("")
	if err != nil {
		f.Fatal(err)
	}
	for _, s := range []string{"", "# c", "h " + p.Authorized, "@revoked h " + p.Authorized, "|1|a|b " + p.Authorized, "a b c", "h ssh-ed25519"} {
		f.Add(s, 4, 256)
	}
	f.Fuzz(func(t *testing.T, text string, maxLines, maxBytes int) {
		lim := sshkey.Limits{MaxLines: maxLines, MaxBytes: maxBytes}
		keys, err := sshkey.ParseKnownHosts(text, lim)
		if err != nil {
			if !errors.Is(err, sshkey.ErrLimit) && !errors.Is(err, sshkey.ErrKnownHosts) {
				t.Fatalf("unclassified error: %v", err)
			}
			return
		}
		if mb := lim.MaxBytes; mb == 0 && len(text) > sshkey.DefaultMaxBytes || mb > 0 && len(text) > mb {
			t.Fatalf("accepted %d bytes over the limit", len(text))
		}
		ml := lim.MaxLines
		if ml == 0 {
			ml = sshkey.DefaultMaxLines
		}
		if ml > 0 && len(keys) > ml {
			t.Fatalf("accepted %d entries over the limit %d", len(keys), ml)
		}
		for _, k := range keys {
			if k.Key == nil {
				t.Fatal("entry without a key")
			}
		}
	})
}
