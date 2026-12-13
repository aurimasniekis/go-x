package spa_test

import (
	"errors"
	"net/http"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/spa"
)

func twoShells() fstest.MapFS {
	files := testTree()
	files["tg.html"] = &fstest.MapFile{Data: []byte("<html><title>tg</title></html>")}
	files["private/a.txt"] = &fstest.MapFile{Data: []byte("a")}
	files["secret"] = &fstest.MapFile{Data: []byte("s")}
	return files
}

func TestShellAndHidden(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		opts   []spa.Option
		target string
		code   int
		body   string // substring, "" to skip
	}{
		{"default shell for route", nil, "/some/route", 200, "<title>App</title>"},
		{"default tg.html is a file", nil, "/tg.html", 200, "<title>tg</title>"},
		{"custom shell for route", []spa.Option{spa.WithShell("tg.html")}, "/some/route", 200, "<title>tg</title>"},
		{"custom shell at root", []spa.Option{spa.WithShell("/tg.html")}, "/", 200, "<title>tg</title>"},
		{"custom shell direct", []spa.Option{spa.WithShell("tg.html")}, "/tg.html", 200, "<title>tg</title>"},
		{"index.html plain file with custom shell", []spa.Option{spa.WithShell("tg.html")}, "/index.html", 200, "<title>App</title>"},
		{"hidden direct", []spa.Option{spa.WithHidden("tg.html")}, "/tg.html", 404, ""},
		{"hidden not fallback", []spa.Option{spa.WithHidden("tg.html")}, "/some/route", 200, "<title>App</title>"},
		{"hidden no extension", []spa.Option{spa.WithHidden("secret")}, "/secret", 404, ""},
		{"hidden directory", []spa.Option{spa.WithHidden("private/")}, "/private/a.txt", 404, ""},
		{"hidden directory route", []spa.Option{spa.WithHidden("private")}, "/private", 404, ""},
		{"hidden unrelated stays", []spa.Option{spa.WithHidden("private")}, "/robots.txt", 200, ""},
		{"hidden calls add up", []spa.Option{spa.WithHidden("secret"), spa.WithHidden("tg.html")}, "/tg.html", 404, ""},
		{"hidden default shell", []spa.Option{spa.WithShell("tg.html"), spa.WithHidden("index.html")}, "/index.html", 404, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := do(t, newHandler(t, twoShells(), tc.opts...), http.MethodGet, tc.target)
			if rec.Code != tc.code {
				t.Fatalf("status = %d, want %d", rec.Code, tc.code)
			}
			if tc.body != "" && !contains(rec.Body.String(), tc.body) {
				t.Fatalf("body = %q, want it to contain %q", rec.Body.String(), tc.body)
			}
		})
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestShellMissingIsNotBuilt(t *testing.T) {
	t.Parallel()
	h := newHandler(t, testTree(), spa.WithShell("tg.html"))
	if h.Built() {
		t.Fatal("Built = true without the custom shell file")
	}
	if rec := do(t, h, http.MethodGet, "/route"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestShellHiddenInvalidOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []spa.Option
	}{
		{"empty shell", []spa.Option{spa.WithShell("")}},
		{"invalid shell", []spa.Option{spa.WithShell("a/../b")}},
		{"empty hidden", []spa.Option{spa.WithHidden("")}},
		{"hidden shell", []spa.Option{spa.WithHidden("index.html")}},
		{"hidden shell dir", []spa.Option{spa.WithShell("tg/x.html"), spa.WithHidden("tg")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := spa.New(twoShells(), tc.opts...); !errors.Is(err, spa.ErrInvalidOption) {
				t.Fatalf("err = %v, want ErrInvalidOption", err)
			}
		})
	}
}
