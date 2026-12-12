package endpoint_test

import (
	"bytes"
	"errors"
	"io/fs"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core/internal/endpoint"
)

func TestSession(t *testing.T) {
	t.Parallel()
	tests := []struct {
		raw, want string
		ok        bool
	}{
		{"", "default", true},
		{"  ", "default", true},
		{"smoke ", "smoke", true},
		{"MyTest.1-_", "MyTest.1-_", true},
		{"a/b", "", false},
		{`a\b`, "", false},
		{"a:b", "", false},
		{"..", "", false},
		{".", "", false},
		{"a\tb", "", false},
		{"a\u0085b", "", false},
		{`a"b`, "", false},
	}
	for _, tt := range tests {
		got, err := endpoint.Session(tt.raw)
		if (err == nil) != tt.ok || got != tt.want {
			t.Errorf("Session(%q) = %q, %v", tt.raw, got, err)
		}
		if err != nil && !errors.Is(err, endpoint.ErrSession) {
			t.Errorf("Session(%q) error %v", tt.raw, err)
		}
	}
}

func envOf(vars map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := vars[k]
		return v, ok
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()
	configFile := func(want, text string) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) {
			if p != want {
				return nil, fs.ErrNotExist
			}
			return []byte(text), nil
		}
	}
	tests := []struct {
		name       string
		vars       map[string]string
		runUser    bool
		readFile   func(string) ([]byte, error)
		session    string
		wantSocket string
		wantHolder string
		wantState  string
		wantErr    error
	}{
		{
			name:       "HC_SOCKET wins",
			vars:       map[string]string{"HOME": "/h", "HC_SOCKET": "/x/core.sock", "XDG_RUNTIME_DIR": "/run"},
			readFile:   configFile("/h/.config/herdr-core/config.toml", `socket = "/cfg.sock"`),
			session:    "default",
			wantSocket: "/x/core.sock", wantHolder: "/x/core.holder.sock", wantState: "/h/.local/state/herdr-core/default",
		},
		{
			name:       "config socket",
			vars:       map[string]string{"HOME": "/h", "XDG_CONFIG_HOME": "/c", "XDG_RUNTIME_DIR": "/run"},
			readFile:   configFile("/c/herdr-core/config.toml", "# hc\nsocket = '/cfg/hc'\n"),
			session:    "default",
			wantSocket: "/cfg/hc", wantHolder: "/cfg/hc.holder.sock", wantState: "/h/.local/state/herdr-core/default",
		},
		{
			name:       "runtime dir",
			vars:       map[string]string{"HOME": "/h", "XDG_RUNTIME_DIR": "/run/u/", "XDG_STATE_HOME": "/s"},
			readFile:   configFile("/h/.config/herdr-core/config.toml", "notes = false\n"),
			session:    "work",
			wantSocket: "/run/u/herdr-core/work.sock", wantHolder: "/run/u/herdr-core/work.holder.sock", wantState: "/s/herdr-core/work",
		},
		{
			name:       "run user dir",
			vars:       map[string]string{"HOME": "/h"},
			runUser:    true,
			session:    "default",
			wantSocket: "/run/user/501/herdr-core/default.sock", wantHolder: "/run/user/501/herdr-core/default.holder.sock", wantState: "/h/.local/state/herdr-core/default",
		},
		{
			name:       "state dir",
			vars:       map[string]string{"HOME": "/h"},
			session:    "default",
			wantSocket: "/h/.local/state/herdr-core/default/default.sock", wantHolder: "/h/.local/state/herdr-core/default/default.holder.sock", wantState: "/h/.local/state/herdr-core/default",
		},
		{
			name:       "no home",
			vars:       map[string]string{},
			session:    "s",
			wantSocket: "/.local/state/herdr-core/s/s.sock", wantHolder: "/.local/state/herdr-core/s/s.holder.sock", wantState: "/.local/state/herdr-core/s",
		},
		{
			name:    "too long",
			vars:    map[string]string{"HOME": "/h", "XDG_RUNTIME_DIR": "/" + strings.Repeat("r", 70)},
			session: "default",
			wantErr: endpoint.ErrTooLong,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			env := endpoint.Env{
				Lookup:   envOf(tt.vars),
				UID:      501,
				IsDir:    func(p string) bool { return tt.runUser && p == "/run/user/501" },
				ReadFile: tt.readFile,
				MaxPath:  103,
			}
			p, err := endpoint.Resolve(env, tt.session)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if p.Socket != tt.wantSocket || p.Holder != tt.wantHolder || p.State != tt.wantState {
				t.Fatalf("got %+v", p)
			}
		})
	}
}

func TestResolveLengthCountsTheHolder(t *testing.T) {
	t.Parallel()
	// The socket fits; the holder socket plus its id does not.
	sock := "/" + strings.Repeat("s", 85) + ".sock"
	env := endpoint.Env{Lookup: envOf(map[string]string{"HC_SOCKET": sock}), MaxPath: 103}
	if _, err := endpoint.Resolve(env, "default"); !errors.Is(err, endpoint.ErrTooLong) {
		t.Fatalf("err = %v", err)
	}
	env.MaxPath = 107
	if _, err := endpoint.Resolve(env, "default"); err != nil {
		t.Fatalf("107: %v", err)
	}
	env.MaxPath = 0
	if _, err := endpoint.Resolve(env, "default"); err != nil && endpoint.MaxSocketPath >= 107 {
		t.Fatalf("default max: %v", err)
	}
}

func TestHolderPath(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"/a/b.sock":   "/a/b.holder.sock",
		"/a/b":        "/a/b.holder.sock",
		"/a/b.c.sock": "/a/b.c.holder.sock",
		"/a/.sock":    "/a/.sock.holder.sock",
		"/a/b.":       "/a/b.holder.sock",
		"rel":         "rel.holder.sock",
	}
	for sock, want := range tests {
		env := endpoint.Env{Lookup: envOf(map[string]string{"HC_SOCKET": sock}), MaxPath: 1000}
		p, err := endpoint.Resolve(env, "default")
		if err != nil || p.Holder != want {
			t.Errorf("%s: holder %q (%v), want %q", sock, p.Holder, err, want)
		}
	}
}

func TestConfigSocket(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, text, want string
		ok               bool
	}{
		{"basic", `socket = "/run/hc.sock"`, "/run/hc.sock", true},
		{"literal with comment", "socket='/a b' # here\n", "/a b", true},
		{"escapes", `socket = "/a\\bA\t"`, "/a\\bA\t", true},
		{"quoted key", `"socket" = "/q"`, "/q", true},
		{"multi-line basic", "socket = \"\"\"\n/m\\\n   x\"\"\"\n", "/mx", true},
		{"multi-line literal", "socket = '''\n/l'''", "/l", true},
		{"multi-line literal ending in quotes", "socket = '''/l'''''", "/l''", true},
		{"multi-line basic ending in quotes", `socket = """/l"""""`, `/l""`, true},
		{"crlf", "notes = true\r\nsocket = \"/c\"\r\n", "/c", true},
		{
			"other values first",
			"shell = [\"nu\", '-l', [1, 2], ] # c\nwait_timeout = 1.5\nnotes = false\n" +
				"x = { a = 1, b = \"}\" }\ny = {}\nd = 1979-05-27T07:32:00Z\nm = \"\"\"\nsocket = \"no\"\n\"\"\"\nsocket = \"/yes\"\n",
			"/yes", true,
		},
		{"inside a table", "[t]\nsocket = \"/no\"\n", "", false},
		{"before a table", "socket = \"/a\"\n[t]\nsocket = \"/no\"\n", "/a", true},
		{"dotted key", `a.socket = "/no"`, "", false},
		{"dotted socket", `socket.x = "/no"`, "", false},
		{"missing", "notes = true\n", "", false},
		{"empty", "", "", false},
		{"not a string", "socket = 5", "", false},
		{"twice", "socket = \"/a\"\nsocket = \"/b\"\n", "", false},
		{"broken file", "socket = \"/a\"\nnotes = \n", "", false},
		{"unterminated", `socket = "/a`, "", false},
		{"newline in string", "socket = \"/a\nb\"", "", false},
		{"trailing junk", `socket = "/a" b`, "", false},
		{"bad escape", `socket = "\q"`, "", false},
		{"no equals", "socket \"/a\"", "", false},
		{"control char", "socket = '/a\x01'", "", false},
		{"bad array", "x = [1 2]\nsocket = \"/a\"", "", false},
		{"bad inline table", "x = { a }\nsocket = \"/a\"", "", false},
		{"short unicode escape", `socket = "\u12"`, "", false},
		{"spaced date", "d = 1979-05-27 07:32:00\nsocket = \"/d\"", "/d", true},
		{"spaced junk", "d = 1979 05\nsocket = \"/d\"", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := endpoint.ConfigSocket([]byte(tt.text))
			if got != tt.want || ok != tt.ok {
				t.Fatalf("ConfigSocket = %q, %v; want %q, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

func FuzzConfigSocket(f *testing.F) {
	for _, s := range []string{
		`socket = "/a"`, "shell = [\"a\", [1]]\nsocket = '/b'", "x = {a = \"}\"}\n[t]\n", `socket = """a\
		b"""`, "socket = '''x'''''",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, text []byte) {
		socket, ok := endpoint.ConfigSocket(text)
		if !ok && socket != "" {
			t.Fatalf("not found but %q", socket)
		}
	})
}

const secretHex = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

func TestParseRecord(t *testing.T) {
	t.Parallel()
	good := "hc-tcp1 4242 " + secretHex + "\n"
	r, err := endpoint.ParseRecord([]byte(good))
	if err != nil || r.Port != 4242 || r.Secret[31] != 0x1f {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err := endpoint.ParseRecord([]byte(strings.TrimSuffix(good, "\n"))); err != nil || r.Port != 4242 {
		t.Fatalf("without newline: %v", err)
	}
	bad := []string{
		"",
		"hc-tcp2 4242 " + secretHex,
		"hc-tcp1 4242" + secretHex,
		"hc-tcp1 0 " + secretHex,
		"hc-tcp1 65536 " + secretHex,
		"hc-tcp1 -1 " + secretHex,
		"hc-tcp1 4242 " + secretHex[:62],
		"hc-tcp1 4242 " + secretHex[:62] + "zz",
		"hc-tcp1 4242 " + secretHex + "\n\n",
		"hc-tcp1 4242 " + secretHex + strings.Repeat(" ", 60),
	}
	for _, b := range bad {
		if _, err := endpoint.ParseRecord([]byte(b)); !errors.Is(err, endpoint.ErrRecord) {
			t.Errorf("%q: %v", b, err)
		}
	}
}

func FuzzParseRecord(f *testing.F) {
	f.Add([]byte("hc-tcp1 4242 " + secretHex + "\n"))
	f.Add([]byte("hc-tcp1 1 x"))
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := endpoint.ParseRecord(b)
		if err == nil && r.Port == 0 {
			t.Fatal("zero port accepted")
		}
	})
}

func TestHandshake(t *testing.T) {
	t.Parallel()
	var secret, other [32]byte
	secret[0], other[0] = 1, 2
	tests := []struct {
		name         string
		client       [32]byte
		wantClient   error
		wantServer   error
		serverSecret [32]byte
	}{
		{name: "ok", client: secret, serverSecret: secret},
		{name: "server does not know the secret", client: secret, serverSecret: other, wantClient: endpoint.ErrHandshake},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			a, b := net.Pipe()
			defer func() { _ = a.Close() }()
			done := make(chan error, 1)
			go func() {
				defer func() { _ = b.Close() }()
				done <- endpoint.ServeHandshake(b, tt.serverSecret, bytes.Repeat([]byte{7}, 16))
			}()
			err := endpoint.Handshake(a, tt.client, bytes.NewReader(bytes.Repeat([]byte{9}, 16)))
			if !errors.Is(err, tt.wantClient) && (err != nil || tt.wantClient != nil) {
				t.Fatalf("client: %v", err)
			}
			_ = a.Close()
			serr := <-done
			if tt.wantClient == nil && serr != nil {
				t.Fatalf("server: %v", serr)
			}
		})
	}
}

func TestHandshakeIOErrors(t *testing.T) {
	t.Parallel()
	var secret [32]byte
	if err := endpoint.Handshake(&bytes.Buffer{}, secret, bytes.NewReader(nil)); err == nil {
		t.Fatal("short nonce")
	}
	a, b := net.Pipe()
	_ = b.Close()
	if err := endpoint.Handshake(a, secret, bytes.NewReader(make([]byte, 16))); err == nil {
		t.Fatal("closed peer")
	}
	// A server that answers its proof but then refuses.
	c, d := net.Pipe()
	defer func() { _ = c.Close() }()
	go func() {
		defer func() { _ = d.Close() }()
		hello := make([]byte, 20)
		_, _ = d.Read(hello)
		ns := make([]byte, 16)
		var srv bytes.Buffer
		_ = endpoint.ServeHandshake(&fakeRW{in: bytes.NewReader(slices.Concat(hello, make([]byte, 32))), out: &srv}, secret, ns)
		_, _ = d.Write(srv.Bytes()[:48])
		proof := make([]byte, 32)
		_, _ = d.Read(proof)
		_, _ = d.Write([]byte{'X'})
	}()
	if err := endpoint.Handshake(c, secret, bytes.NewReader(make([]byte, 16))); !errors.Is(err, endpoint.ErrHandshake) {
		t.Fatalf("refused: %v", err)
	}
}

type fakeRW struct {
	in  *bytes.Reader
	out *bytes.Buffer
}

func (f *fakeRW) Read(p []byte) (int, error)  { return f.in.Read(p) }
func (f *fakeRW) Write(p []byte) (int, error) { return f.out.Write(p) }

func TestServeHandshakeBadMagic(t *testing.T) {
	t.Parallel()
	var secret [32]byte
	rw := &fakeRW{in: bytes.NewReader(bytes.Repeat([]byte("x"), 20)), out: &bytes.Buffer{}}
	if err := endpoint.ServeHandshake(rw, secret, make([]byte, 16)); !errors.Is(err, endpoint.ErrHandshake) {
		t.Fatal(err)
	}
}
