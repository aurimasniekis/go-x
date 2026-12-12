package script_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/hostexec/internal/script"
)

const marker = "0123456789abcdef0123456789abcdef"

// dumpArgs prints every argument, the working directory and two variables
// as NUL-terminated fields, then copies stdin.
const dumpArgs = `for a; do printf '%s\0' "$a"; done
printf 'PWD=%s\0' "$(pwd -P)"
printf 'X=%s\0' "${X-unset}"
printf 'U=%s\0' "${U-unset}"
cat`

type result struct {
	stdout string // after the marker
	status string
	pre    string
	code   int
}

// run executes bootstrap under sh with spec framed on stdin, followed by
// input.
func run(t *testing.T, bootstrap string, spec script.Spec, input string, env ...string) result {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", bootstrap)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = strings.NewReader(string(script.Build(spec)) + input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var r result
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		r.code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	var out, pre bytes.Buffer
	if _, err := script.SkipToMarker(&out, &stdout, spec.Marker); err != nil {
		t.Fatal(err)
	}
	status, rest, err := script.ReadStatus(&stderr, spec.Marker, &pre)
	if err != nil {
		t.Fatal(err)
	}
	if len(rest) > 0 {
		t.Errorf("unexpected stderr after status: %q", rest)
	}
	r.stdout, r.status, r.pre = out.String(), status, pre.String()
	return r
}

func TestBootstrap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"plain", "with space", "it's", "$HOME", "`id`", "a\nb", "\xff", "", "-n", "*"}
	for _, bootstrap := range []string{script.Bootstrap, script.Login} {
		spec := script.Spec{
			Marker: marker,
			Dir:    dir,
			Unset:  []string{"U"},
			Env:    []string{"X=va'lue $y\nz"},
			Args:   append([]string{"/bin/sh", "-c", dumpArgs, "sh"}, args...),
		}
		r := run(t, bootstrap, spec, "stdin data\x00\xff", "U=inherited", "X=old")
		if r.code != 0 || !strings.HasPrefix(r.status, "pid ") {
			t.Fatalf("code %d, status %q, pre %q", r.code, r.status, r.pre)
		}
		fields := strings.Split(r.stdout, "\x00")
		want := slices.Concat(args, []string{"PWD=" + resolved, "X=va'lue $y\nz", "U=unset", "stdin data\x00\xff"})
		got := slices.Concat(fields[:len(args)+3], []string{strings.Join(fields[len(args)+3:], "\x00")})
		if !slices.Equal(got, want) {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	}
}

func TestBootstrapFailures(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		dir    string
		args   []string
		status string
		code   int
	}{
		{"not found", "", []string{"hostexec-no-such-program"}, "notfound", 127},
		{"missing dir", "/hostexec/no/such/dir", []string{"true"}, "nodir", 126},
		{"dir is a file", file, []string{"true"}, "nodir", 126},
		{"exit code", "", []string{"/bin/sh", "-c", "exit 7"}, "pid", 7},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := run(t, script.Bootstrap, script.Spec{Marker: marker, Dir: tt.dir, Args: tt.args}, "")
			if r.code != tt.code || !strings.HasPrefix(r.status, tt.status) {
				t.Errorf("code %d status %q, want %d %q", r.code, r.status, tt.code, tt.status)
			}
		})
	}
}

func TestFrame(t *testing.T) {
	t.Parallel()
	if got := string(script.Frame("abc")); got != "3\nabc" {
		t.Errorf("Frame = %q", got)
	}
}
