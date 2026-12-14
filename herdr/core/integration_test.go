//go:build integration && unix

package core_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/hostexec"
)

// The integration tests run a real herdr-core, given by HERDR_CORE_BIN,
// in a session of their own: its own HOME, XDG directories, socket and
// session name, with every HC_ variable of the calling environment
// removed. They stop the core they started, also when they fail, and
// never reach the user's own cores. Terminals run only sh, cat and
// printf.
//
//	HERDR_CORE_BIN=$(command -v herdr-core) go test -tags integration -run Integration ./herdr/core

const itestSession = "gox-itest"

type itest struct {
	bin  string
	dir  string
	home core.Home
	host *hostexec.Host
	cli  core.CLI
}

func newITest(t *testing.T) *itest {
	t.Helper()
	bin := os.Getenv("HERDR_CORE_BIN")
	if bin == "" {
		t.Skip("HERDR_CORE_BIN is not set")
	}
	// /tmp, not os.TempDir: macOS's per-user TMPDIR leaves too little of
	// the 103-byte socket path limit.
	dir, err := os.MkdirTemp("/tmp", "hc") //nolint:usetesting // t.TempDir is too long for a Unix socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	home := core.Home{Dir: dir, Session: itestSession}
	env, err := home.Env()
	if err != nil {
		t.Fatal(err)
	}
	unset := home.Unset()
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "HC_") {
			unset = append(unset, name)
		}
	}
	env = append(env,
		"HOME="+dir,
		"SHELL=/bin/sh",
		"PATH="+filepath.Dir(bin)+":/usr/bin:/bin",
		"HC_QUIET_MS=100",
		"HC_SETTLE_MS=0",
	)
	host := hostexec.Local(hostexec.WithEnv(env...), hostexec.WithUnset(unset...))
	it := &itest{bin: bin, dir: dir, home: home, host: host, cli: core.CLI{Host: host, Path: bin}}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := home.Write(ctx, host, core.Config{Shell: []string{"/bin/sh"}, Notes: new(false)}); err != nil {
		t.Fatal(err)
	}
	tpl := core.Template{Name: "echo", Description: "Echoes its task", Command: "cat", ReadyWhenQuiet: true, Body: "Task:"}
	if err := home.WriteTemplate(ctx, host, tpl); err != nil {
		t.Fatal(err)
	}
	// Registered before the start, so a half-started core is stopped too.
	// Cleanups run after t.Context is canceled: use a fresh one.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := it.cli.StopServer(ctx); err != nil {
			t.Errorf("stop the test core: %v", err)
		}
	})
	status, err := it.cli.StartServer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.PID == 0 || status.Version == "" {
		t.Fatalf("status %+v", status)
	}
	return it
}

func (it *itest) dial(t *testing.T) *core.Client {
	t.Helper()
	c, err := it.home.Dial(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func ictx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

//nolint:paralleltest // one real core, shared by subtests that run in order
func TestIntegration(t *testing.T) {
	it := newITest(t)

	t.Run("version", func(t *testing.T) {
		v, err := it.cli.Version(ictx(t))
		if err != nil || v == "" {
			t.Fatalf("%q %v", v, err)
		}
	})

	t.Run("socket", func(t *testing.T) {
		p, err := it.home.Paths()
		if err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Stat(p.Socket); err != nil || fi.Mode()&os.ModeSocket == 0 {
			t.Fatalf("socket %v %v", fi, err)
		}
	})

	t.Run("discover", func(t *testing.T) { itDiscover(t, it) })
	t.Run("run and wait", func(t *testing.T) { itRun(t, it) })
	t.Run("send read keys interrupt", func(t *testing.T) { itInteractive(t, it) })
	t.Run("attach", func(t *testing.T) { itAttach(t, it) })
	t.Run("events", func(t *testing.T) { itEvents(t, it) })
	t.Run("secret env", func(t *testing.T) { itSecretEnv(t, it) })
	t.Run("put exec files", func(t *testing.T) { itFiles(t, it) })
	t.Run("docs", func(t *testing.T) { itDocs(t, it) })
	t.Run("templates", func(t *testing.T) { itTemplates(t, it) })
	t.Run("dial command", func(t *testing.T) { itDialCommand(t, it) })
	t.Run("server status", func(t *testing.T) {
		c := it.dial(t)
		s, err := c.ServerStatus(ictx(t))
		if err != nil || s.Core.Name == "" {
			t.Fatalf("%+v %v", s, err)
		}
	})
}

func itDiscover(t *testing.T, it *itest) {
	t.Helper()
	c := it.dial(t)
	raw, err := c.Discover(ictx(t))
	if err != nil {
		t.Fatal(err)
	}
	type schema struct {
		Info    struct{ Version string } `json:"info"`
		Methods []struct{ Name string }  `json:"methods"`
	}
	var got, released schema
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("testdata/released.openrpc.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &released); err != nil {
		t.Fatal(err)
	}
	names := func(s schema) []string {
		var out []string
		for _, m := range s.Methods {
			out = append(out, m.Name)
		}
		slices.Sort(out)
		return out
	}
	have := names(got)
	for _, m := range names(released) {
		if !slices.Contains(have, m) {
			t.Errorf("the core lacks released method %s", m)
		}
	}
	if got.Info.Version == released.Info.Version && !slices.Equal(have, names(released)) {
		t.Errorf("version %s: methods differ from testdata/released.openrpc.json:\n got %q\nwant %q",
			got.Info.Version, have, names(released))
	}
	for _, m := range have {
		if !c.HasMethod(m) {
			t.Errorf("hello does not list %s", m)
		}
	}
}

func itRun(t *testing.T, it *itest) {
	t.Helper()
	c := it.dial(t)
	ctx := ictx(t)
	r, err := c.Run(ctx, core.RunRequest{
		Argv: []string{"sh", "-c", `printf 'hello %s\n' "$X"; exit 3`}, Cwd: it.dir,
		Env: map[string]string{"X": "world"}, Wait: true, Labels: map[string]string{"itest": "run"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Output, "hello world") || r.Wait == nil || !r.Wait.Ended || r.Wait.ExitCode == nil || *r.Wait.ExitCode != 3 {
		t.Fatalf("run %+v wait %+v", r, r.Wait)
	}
	got, err := c.Get(ctx, r.Address)
	if err != nil || got.Live() || got.Reason != core.ReasonExited {
		t.Fatalf("get %+v %v", got, err)
	}
	list, err := c.List(ctx, core.ListRequest{All: true, Labels: map[string]string{"itest": "run"}})
	if err != nil || len(list.Terminals) != 1 || list.Terminals[0].Address != r.Address {
		t.Fatalf("list %+v %v", list, err)
	}
	if err := c.Remove(ctx, r.Address); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(ctx, r.Address); core.KindOf(err) != core.KindNotFound {
		t.Fatalf("get after remove: %v", err)
	}
}

func itInteractive(t *testing.T, it *itest) {
	t.Helper()
	c := it.dial(t)
	ctx := ictx(t)
	r, err := c.Run(ctx, core.RunRequest{Argv: []string{"cat"}, Cwd: it.dir, Name: "itcat"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = c.Kill(context.WithoutCancel(ctx), r.Address) }()
	if _, err := c.Label(ctx, "itcat", map[string]string{"role": "echo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Keep(ctx, "itcat", true); err != nil {
		t.Fatal(err)
	}
	// An observer sees all output from here on, so nothing is missed
	// between a send and a check.
	watch, err := c.Attach(ctx, core.AttachRequest{Terminal: "itcat", Cols: 80, Rows: 24, Observe: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watch.Close() }()
	if _, err := c.Send(ctx, core.SendRequest{Terminal: "itcat", Text: "ping-1"}); err != nil {
		t.Fatal(err)
	}
	waitOutput(ctx, t, watch, "ping-1")
	s, err := c.Read(ctx, core.ReadRequest{Terminal: "itcat"})
	if err != nil || !strings.Contains(s.Text, "ping-1") {
		t.Fatalf("read %+v %v", s, err)
	}
	if _, err := c.Keys(ctx, "itcat", "p", "o", "n", "g", "enter"); err != nil {
		t.Fatal(err)
	}
	waitOutput(ctx, t, watch, "pong")
	// Output printed after a wait starts ends it.
	waited := make(chan *core.WaitResult, 1)
	go func() {
		w, _ := c.Wait(ctx, core.WaitRequest{Terminal: "itcat", Output: "late-line", Timeout: 20 * time.Second})
		waited <- w
	}()
	for w := (*core.WaitResult)(nil); w == nil; {
		if _, err := c.Send(ctx, core.SendRequest{Terminal: "itcat", Text: "late-line"}); err != nil {
			t.Fatal(err)
		}
		waitOutput(ctx, t, watch, "late-line")
		select {
		case w = <-waited:
			if w == nil || w.Reason != core.WaitOutput {
				t.Fatalf("wait %+v", w)
			}
		case <-time.After(time.Second):
			// The wait may have started after that line: send another.
		}
	}
	if _, err := c.Keys(ctx, "itcat"); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("no keys: %v", err)
	}
	ir, err := c.Interrupt(ctx, "itcat", 10*time.Second)
	if err != nil || ir.Key == "" {
		t.Fatalf("interrupt %+v %v", ir, err)
	}
	if _, err := c.Send(ctx, core.SendRequest{Terminal: "nonexistent-terminal", Text: "x"}); core.KindOf(err) != core.KindNotFound {
		t.Fatalf("send to a missing terminal: %v", err)
	}
}

// waitOutput reads s until its output contains text.
func waitOutput(ctx context.Context, t *testing.T, s *core.Stream, text string) {
	t.Helper()
	var seen bytes.Buffer
	for !bytes.Contains(seen.Bytes(), []byte(text)) {
		ch, err := s.Next(ctx)
		if err != nil {
			t.Fatalf("waiting for %q: %v (seen %q)", text, err, seen.Bytes())
		}
		if ch.Kind == core.ChunkOutput {
			seen.Write(ch.Data)
		}
	}
}

func itAttach(t *testing.T, it *itest) {
	t.Helper()
	c := it.dial(t)
	ctx := ictx(t)
	r, err := c.Run(ctx, core.RunRequest{Argv: []string{"cat"}, Cwd: it.dir, Size: &core.Size{Cols: 80, Rows: 24}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Attach(ctx, core.AttachRequest{Terminal: r.Address, Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	if s.Terminal().Address != r.Address {
		t.Fatalf("attached to %+v", s.Terminal())
	}
	if _, err := s.Write([]byte("attached-abc\r")); err != nil {
		t.Fatal(err)
	}
	waitOutput(ctx, t, s, "attached-abc")
	if err := s.Resize(90, 20); err != nil {
		t.Fatal(err)
	}
	if err := s.Focus(true); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Kill(ctx, r.Address); err != nil {
		t.Fatal(err)
	}
	for {
		_, err := s.Next(ctx)
		if err != nil {
			break
		}
	}
	end, ok := s.End()
	if !ok || end.Reason == "" {
		t.Fatalf("end %+v %v", end, ok)
	}
	if _, err := s.Write([]byte("late")); !errors.Is(err, core.ErrStreamEnded) || !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("write after end: %v", err)
	}
	_ = s.Close()
}

func itEvents(t *testing.T, it *itest) {
	t.Helper()
	c := it.dial(t)
	ctx := ictx(t)
	labels := map[string]string{"itest": "events"}
	sub, err := c.Subscribe(ctx, core.SubscribeRequest{Labels: labels})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Close() }()
	view := core.NewView(sub.Snapshot())
	r, err := c.Run(ctx, core.RunRequest{Argv: []string{"sh", "-c", "printf done"}, Cwd: it.dir, Labels: labels})
	if err != nil {
		t.Fatal(err)
	}
	var types []core.EventType
	for ev, err := range sub.All(ctx) {
		if err != nil {
			t.Fatalf("events %v after %q", err, types)
		}
		types = append(types, ev.Type)
		view.Apply(ev)
		if ev.Type == core.EventFinished && ev.Terminal == r.Address {
			break
		}
	}
	if !slices.Contains(types, core.EventCreated) {
		t.Fatalf("events %q", types)
	}
	term, ok := view.Terminal(r.Address)
	if !ok || term.Live() {
		t.Fatalf("view %+v %v", term, ok)
	}
	_ = c.Remove(ctx, r.Address)
}

func itFiles(t *testing.T, it *itest) {
	t.Helper()
	c := it.dial(t)
	ctx := ictx(t)
	r, err := c.Run(ctx, core.RunRequest{Argv: []string{"cat"}, Cwd: it.dir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = c.Kill(context.WithoutCancel(ctx), r.Address) }()

	small := []byte("put data\n")
	big := bytes.Repeat([]byte("0123456789abcdef"), 1<<17) // 2 MiB: chunked when offered
	for name, data := range map[string][]byte{"small.txt": small, "big.bin": big} {
		p, err := c.Put(ctx, core.PutRequest{Terminal: r.Address, Name: name, Data: data})
		if err != nil {
			t.Fatalf("put %s: %v", name, err)
		}
		if p.Bytes != len(data) {
			t.Fatalf("put %s: %+v", name, p)
		}
		got, err := os.ReadFile(p.Path)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("put %s: read back %d bytes, %v", name, len(got), err)
		}
	}

	x, err := c.Exec(ctx, core.ExecRequest{Argv: []string{"cat"}, Cwd: it.dir, Input: []byte("stdin text")})
	if err != nil || x.Code == nil || *x.Code != 0 || string(x.Stdout) != "stdin text" {
		t.Fatalf("exec %+v %v", x, err)
	}
	x, err = c.Exec(ctx, core.ExecRequest{Line: "printf err >&2; exit 4", Cwd: it.dir})
	if err != nil || x.Code == nil || *x.Code != 4 || string(x.Stderr) != "err" {
		t.Fatalf("exec line %+v %v", x, err)
	}

	f := core.FileRequest{Path: filepath.Join(it.dir, "notes.txt")}
	if _, err := c.WriteFile(ctx, f, []byte("one\ntwo\nthree\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.EditFile(ctx, f, core.Edit{Old: "two", New: "2"}); err != nil {
		t.Fatal(err)
	}
	rd, err := c.ReadFile(ctx, f, 0, 0)
	if err != nil || !strings.Contains(rd.Text, "2") || strings.Contains(rd.Text, "two") {
		t.Fatalf("read %+v %v", rd, err)
	}
	if _, err := c.EditFile(ctx, f, core.Edit{Old: "absent", New: "x"}); err == nil {
		t.Fatal("edit of absent text accepted")
	}
}

func itDocs(t *testing.T, it *itest) {
	t.Helper()
	c := it.dial(t)
	ctx := ictx(t)
	d, err := c.GetDoc(ctx, "itest", "")
	if err != nil || string(d.Value) != "null" {
		t.Fatalf("empty doc %+v %v", d, err)
	}
	v, err := c.SetDoc(ctx, core.SetDocRequest{Name: "itest", Value: json.RawMessage(`{"n":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	d, err = c.GetDoc(ctx, "itest", "")
	if err != nil || d.Version != v || !strings.Contains(string(d.Value), `"n":1`) {
		t.Fatalf("doc %+v %v", d, err)
	}
	if _, err := c.SetDoc(ctx, core.SetDocRequest{Name: "itest", Value: json.RawMessage(`2`), Version: v + 100}); core.KindOf(err) == "" {
		t.Fatalf("stale version accepted: %v", err)
	}
}

func itTemplates(t *testing.T, it *itest) {
	t.Helper()
	c := it.dial(t)
	ts, err := c.Templates(ictx(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 1 || ts[0].Name != "echo" || ts[0].Command != "cat" || ts[0].Error != "" {
		t.Fatalf("templates %+v", ts)
	}
}

func itDialCommand(t *testing.T, it *itest) {
	t.Helper()
	ctx := ictx(t)
	for name, opts := range map[string][]core.Option{
		"autostart":    {core.WithSession(itestSession)},
		"no autostart": {core.WithSession(itestSession), core.WithNoAutostart()},
	} {
		c, err := core.DialCommand(ctx, it.host, opts...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		s, err := c.ServerStatus(ctx)
		if err != nil || s.Core.Name == "" {
			t.Fatalf("%s: status %+v %v", name, s, err)
		}
		_ = c.Close()
	}
	// No autostart for a session without a core: nothing is started.
	_, err := core.DialCommand(ctx, it.host, core.WithSession("gox-itest-none"), core.WithNoAutostart(),
		core.WithConnectEnv("HC_SOCKET="+filepath.Join(it.dir, "none.sock")))
	if !errors.Is(err, core.ErrNotRunning) {
		t.Fatalf("no autostart, no core: %v", err)
	}
}

// itSecretEnv checks the claim of RunRequest.SecretEnv against the real
// core: the value reaches the program, and neither it nor its base64 is
// in the session directory, in Get, List or events, or in an error, and
// no staged file is left.
func itSecretEnv(t *testing.T, it *itest) {
	t.Helper()
	c := it.dial(t)
	ctx := ictx(t)
	const secret = "s3cr3t-itest-\"quoted\"-$HOME-" + "0123456789abcdef" //nolint:gosec // test value
	labels := map[string]string{"itest": "secret"}
	sub, err := c.Subscribe(ctx, core.SubscribeRequest{Labels: labels})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Close() }()

	// The program writes the value outside the session directory.
	out := filepath.Join(t.TempDir(), "seen")
	r, err := c.Run(ctx, core.RunRequest{
		Argv:      []string{"sh", "-c", "printf %s \"$ITEST_SECRET\" > \"$1\"", "sh", out},
		Cwd:       it.dir,
		Labels:    labels,
		SecretEnv: map[string]string{"ITEST_SECRET": secret},
		Wait:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(out); err != nil || string(got) != secret {
		t.Fatalf("program saw %q, %v", got, err)
	}

	var kept [][]byte
	add := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		kept = append(kept, b)
	}
	add(r)
	got, err := c.Get(ctx, r.Address)
	if err != nil {
		t.Fatal(err)
	}
	add(got)
	list, err := c.List(ctx, core.ListRequest{All: true, Labels: labels})
	if err != nil {
		t.Fatal(err)
	}
	add(list)
	add(sub.Snapshot())
	for ev, err := range sub.All(ctx) {
		if err != nil {
			t.Fatalf("events: %v", err)
		}
		add(ev)
		if ev.Type == core.EventFinished && ev.Terminal == r.Address {
			break
		}
	}
	// An error from a bad request must not echo values either.
	_, badErr := c.Run(ctx, core.RunRequest{Argv: []string{"x"}, Line: "y", SecretEnv: map[string]string{"ITEST_SECRET": secret}})
	_, pathErr := c.Run(ctx, core.RunRequest{Argv: []string{"x"}, SecretEnv: map[string]string{"PATH": secret}})
	if !errors.Is(badErr, core.ErrInvalid) || !errors.Is(pathErr, core.ErrInvalid) {
		t.Fatalf("errors: %v, %v", badErr, pathErr)
	}
	kept = append(kept, []byte(badErr.Error()), []byte(pathErr.Error()))

	needles := []string{secret, base64.StdEncoding.EncodeToString([]byte(secret)), "s3cr3t-itest"}
	for _, k := range kept {
		for _, n := range needles {
			if bytes.Contains(k, []byte(n)) {
				t.Fatalf("%q found in %s", n, k)
			}
		}
	}
	err = filepath.WalkDir(it.dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSocket != 0 {
			return nil //nolint:nilerr // best effort: sockets and vanishing files hold no state
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil //nolint:nilerr // best effort
		}
		for _, n := range needles {
			if bytes.Contains(b, []byte(n)) {
				t.Errorf("%q found in the session file %s", n, p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// The staged file is gone: its path is in the recorded line.
	line := strings.Join(got.Argv, " ")
	i := strings.Index(line, "herdr-secret.")
	if i < 0 {
		t.Fatalf("no staging path in the recorded line %q", line)
	}
	staged := line[strings.LastIndex(line[:i], "'")+1:]
	staged = staged[:strings.Index(staged, "/env")+len("/env")]
	if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged file %s: %v", staged, err)
	}
	if _, err := os.Stat(filepath.Dir(staged)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging folder not removed: %v", err)
	}
	_ = c.Remove(ctx, r.Address)
}
