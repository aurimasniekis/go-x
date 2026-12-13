package cli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/buildinfo"
	"github.com/aurimasniekis/go-x/cli"
	"github.com/aurimasniekis/go-x/health"
)

func TestExitCode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want int
	}{
		{"nil", nil, 0},
		{"plain", errors.New("boom"), 1},
		{"usage", fmt.Errorf("bad: %w", cli.ErrUsage), 2},
		{"canceled", fmt.Errorf("stopped: %w", context.Canceled), 130},
		{"explicit", &cli.ExitError{Code: 7}, 7},
		{"explicit wrapped", fmt.Errorf("x: %w", &cli.ExitError{Code: 9, Err: errors.New("y")}), 9},
		{"explicit beats usage", &cli.ExitError{Code: 4, Err: cli.ErrUsage}, 4},
		{"zero code", &cli.ExitError{}, 1},
		{"negative code", &cli.ExitError{Code: -3}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := cli.ExitCode(tt.err); got != tt.want {
				t.Errorf("ExitCode = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestExitError(t *testing.T) {
	t.Parallel()
	cause := errors.New("cause")
	e := &cli.ExitError{Code: 3, Err: cause}
	if e.Error() != "cause" || !errors.Is(e, cause) {
		t.Errorf("Error/Unwrap wrong: %q", e.Error())
	}
	if got := (&cli.ExitError{Code: 3}).Error(); got != "exit status 3" {
		t.Errorf("got %q", got)
	}
}

func TestExecute(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		opts       []cli.Option
		run        cli.Func
		wantCode   int
		wantOut    string
		wantStderr string
	}{
		{"ok", nil, func(_ context.Context, a []string, o, _ io.Writer) error {
			_, _ = fmt.Fprint(o, strings.Join(a, ","))
			return nil
		}, 0, "a,b", ""},
		{"error", nil, func(context.Context, []string, io.Writer, io.Writer) error {
			return errors.New("boom")
		}, 1, "", "boom\n"},
		{"named", []cli.Option{cli.WithName("app")}, func(context.Context, []string, io.Writer, io.Writer) error {
			return fmt.Errorf("%w: nope", cli.ErrUsage)
		}, 2, "", "app: usage error: nope\n"},
		{"quiet exit", nil, func(context.Context, []string, io.Writer, io.Writer) error {
			return &cli.ExitError{Code: 5}
		}, 5, "", ""},
		{"wrapped quiet exit prints context", nil, func(context.Context, []string, io.Writer, io.Writer) error {
			return fmt.Errorf("loading config: %w", &cli.ExitError{Code: 3})
		}, 3, "", "loading config: exit status 3\n"},
		{"nil option", []cli.Option{nil, cli.WithSignals()}, func(context.Context, []string, io.Writer, io.Writer) error {
			return nil
		}, 0, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out, errb bytes.Buffer
			code := cli.Execute(t.Context(), tt.run, []string{"a", "b"}, &out, &errb, tt.opts...)
			if code != tt.wantCode {
				t.Errorf("code = %d, want %d", code, tt.wantCode)
			}
			if tt.wantOut != "" && out.String() != tt.wantOut {
				t.Errorf("stdout = %q, want %q", out.String(), tt.wantOut)
			}
			if errb.String() != tt.wantStderr {
				t.Errorf("stderr = %q, want %q", errb.String(), tt.wantStderr)
			}
		})
	}
}

func TestExecuteCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{})
	done := make(chan int)
	go func() {
		done <- cli.Execute(ctx, func(ctx context.Context, _ []string, _, _ io.Writer) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}, nil, io.Discard, io.Discard)
	}()
	<-started
	cancel()
	if code := <-done; code != cli.ExitInterrupted {
		t.Errorf("code = %d, want %d", code, cli.ExitInterrupted)
	}
}

func commands(out *[]string) []cli.Command {
	rec := func(name string) cli.Func {
		return func(_ context.Context, a []string, _, _ io.Writer) error {
			*out = append(*out, name+":"+strings.Join(a, " "))
			return nil
		}
	}
	return []cli.Command{
		{Name: "serve", Summary: "run it", Run: rec("serve")},
		{Name: "migrate", Summary: "migrate it", Run: rec("migrate")},
	}
}

func TestDispatch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		args      []string
		wantCode  int
		wantCalls []string
		wantOut   string
		wantErr   string
	}{
		{"route", []string{"serve", "-x", "y"}, 0, []string{"serve:-x y"}, "", ""},
		{"second", []string{"migrate"}, 0, []string{"migrate:"}, "", ""},
		{"missing", nil, 2, nil, "", "missing command"},
		{"unknown", []string{"nope"}, 2, nil, "", "unknown command \"nope\""},
		{"help", []string{"help"}, 0, nil, "migrate", ""},
		{"dash help", []string{"--help"}, 0, nil, "serve", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var calls []string
			var out, errb bytes.Buffer
			code := cli.Execute(t.Context(), cli.Dispatch(commands(&calls)...), tt.args, &out, &errb)
			if code != tt.wantCode {
				t.Errorf("code = %d, want %d (stderr %q)", code, tt.wantCode, errb.String())
			}
			if strings.Join(calls, "|") != strings.Join(tt.wantCalls, "|") {
				t.Errorf("calls = %v, want %v", calls, tt.wantCalls)
			}
			if !strings.Contains(out.String(), tt.wantOut) || !strings.Contains(errb.String(), tt.wantErr) {
				t.Errorf("stdout %q / stderr %q miss %q / %q", out.String(), errb.String(), tt.wantOut, tt.wantErr)
			}
		})
	}
}

func TestDispatchPanics(t *testing.T) {
	t.Parallel()
	ok := func(context.Context, []string, io.Writer, io.Writer) error { return nil }
	tests := map[string][]cli.Command{
		"empty name": {{Run: ok}},
		"nil run":    {{Name: "a"}},
		"duplicate":  {{Name: "a", Run: ok}, {Name: "a", Run: ok}},
	}
	for name, cmds := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			cli.Dispatch(cmds...)
		})
	}
}

func TestVersionCommand(t *testing.T) {
	t.Parallel()
	info := buildinfo.Info{Name: "app", Version: "1.2.3", Commit: "abcdef0123456789"}
	run := cli.Dispatch(cli.VersionCommand(info))
	var text, js, errb bytes.Buffer
	if code := cli.Execute(t.Context(), run, []string{"version"}, &text, &errb); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if !strings.Contains(text.String(), "1.2.3") {
		t.Errorf("text = %q", text.String())
	}
	if code := cli.Execute(t.Context(), run, []string{"version", "-json"}, &js, &errb); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if !strings.Contains(js.String(), `"version"`) {
		t.Errorf("json = %q", js.String())
	}
	for _, bad := range [][]string{{"version", "-nope"}, {"version", "extra"}} {
		if code := cli.Execute(t.Context(), run, bad, io.Discard, io.Discard); code != 2 {
			t.Errorf("%v: code = %d, want 2", bad, code)
		}
	}
	if code := cli.Execute(t.Context(), run, []string{"version", "-h"}, io.Discard, io.Discard); code != 0 {
		t.Errorf("-h code = %d", code)
	}
}

func TestHealthcheckCommand(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"status":"unavailable"}`)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	tests := []struct {
		name       string
		defaultURL string
		args       []string
		wantCode   int
		wantOut    string
		wantErr    string
		wantUnheal bool
	}{
		{"default url", srv.URL + "/ok", nil, 0, "ok\n", "", false},
		{"flag url", "", []string{"-url", srv.URL}, 0, "ok\n", "", false},
		{"positional beats flag", "", []string{"-url", srv.URL + "/bad", srv.URL}, 0, "ok\n", "", false},
		{"unhealthy", srv.URL + "/bad", nil, 1, "", "unavailable", true},
		{"no url", "", nil, 2, "", "needs a URL", false},
		{"bad url", "", []string{"ftp://x"}, 1, "", "invalid probe URL", false},
		{"bad timeout", srv.URL, []string{"-timeout", "0s"}, 2, "", "timeout", false},
		{"bad flag", srv.URL, []string{"-wat"}, 2, "", "flag provided but not defined", false},
		{"too many", srv.URL, []string{"a", "b"}, 2, "", "unexpected argument", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out, errb bytes.Buffer
			run := cli.HealthcheckCommand(tt.defaultURL).Run
			err := run(t.Context(), tt.args, &out, &errb)
			if got := cli.ExitCode(err); got != tt.wantCode {
				t.Errorf("code = %d (%v), want %d", got, err, tt.wantCode)
			}
			if out.String() != tt.wantOut {
				t.Errorf("stdout = %q, want %q", out.String(), tt.wantOut)
			}
			all := errb.String()
			if err != nil {
				all += err.Error()
			}
			if !strings.Contains(all, tt.wantErr) {
				t.Errorf("error output %q misses %q", all, tt.wantErr)
			}
			if tt.wantUnheal && !errors.Is(err, health.ErrUnhealthy) {
				t.Errorf("err = %v, want ErrUnhealthy", err)
			}
		})
	}
}

func TestHealthcheckHelp(t *testing.T) {
	t.Parallel()
	var errb bytes.Buffer
	if err := cli.HealthcheckCommand("").Run(t.Context(), []string{"-h"}, io.Discard, &errb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errb.String(), "-timeout") {
		t.Errorf("usage = %q", errb.String())
	}
}

func TestExecuteCanceledIsQuiet(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var errb bytes.Buffer
	code := cli.Execute(ctx, func(ctx context.Context, _ []string, _, _ io.Writer) error {
		return fmt.Errorf("stopping: %w", ctx.Err())
	}, nil, io.Discard, &errb, cli.WithName("app"))
	if code != cli.ExitInterrupted || errb.Len() != 0 {
		t.Errorf("code = %d, stderr = %q; want %d and no output", code, errb.String(), cli.ExitInterrupted)
	}
	// A canceled error while the context is live is a real failure.
	code = cli.Execute(t.Context(), func(context.Context, []string, io.Writer, io.Writer) error {
		return context.Canceled
	}, nil, io.Discard, &errb)
	if code != cli.ExitInterrupted || errb.Len() == 0 {
		t.Errorf("live ctx: code = %d, stderr = %q; want message", code, errb.String())
	}
}

func TestUsageErrorOutput(t *testing.T) {
	t.Parallel()
	var errb bytes.Buffer
	run := cli.Dispatch(cli.VersionCommand(buildinfo.Info{}))
	if code := cli.Execute(t.Context(), run, []string{"nope"}, io.Discard, &errb); code != 2 {
		t.Fatalf("code = %d", code)
	}
	if got := errb.String(); strings.HasSuffix(got, "\n\n") || !strings.HasSuffix(got, "\n") {
		t.Errorf("stderr = %q, want one trailing newline", got)
	}

	// A flag parse error is a usage error that is not printed twice.
	errb.Reset()
	err := cli.VersionCommand(buildinfo.Info{}).Run(t.Context(), []string{"-nope"}, io.Discard, &errb)
	if !errors.Is(err, cli.ErrUsage) || cli.ExitCode(err) != 2 {
		t.Errorf("err = %v, want ErrUsage with code 2", err)
	}
	if !strings.Contains(errb.String(), "Usage: version [flags]") {
		t.Errorf("stderr = %q, want usage header", errb.String())
	}
	errb.Reset()
	if code := cli.Execute(t.Context(), run, []string{"version", "-nope"}, io.Discard, &errb); code != 2 {
		t.Fatalf("code = %d", code)
	}
	if strings.Count(errb.String(), "flag provided but not defined") != 1 || strings.Contains(errb.String(), "usage error") {
		t.Errorf("stderr = %q, want the flag message once", errb.String())
	}
}
