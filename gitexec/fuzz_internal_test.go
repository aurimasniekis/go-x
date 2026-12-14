package gitexec

import (
	"errors"
	"strings"
	"testing"
)

func FuzzCheckConfigList(f *testing.F) {
	for _, s := range []string{
		"local\x00core.sshCommand\n/bin/true\x00", "global\x00core.pager\nless\x00", "", "\x00\x00\x00", "local\x00user.name\nx\x00",
		"local\x00core.fsmonitor\x00", "local\x00pager.x\ntrue \x00", "worktree\x00alias.a\n !x\x00",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, list string) {
		err := checkConfigList(list) // must not panic
		if err != nil {
			var ue *UnsafeConfigError
			if !errors.As(err, &ue) || ue.Key == "" || !errors.Is(err, ErrUnsafeConfig) {
				t.Errorf("unexpected error %v", err)
			}
		}
		// A repository entry for a program-running key is refused when the
		// list is well formed, whatever fields precede it.
		if !strings.Contains(list, "\x00") {
			return
		}
		if n := strings.Count(list, "\x00"); n%2 == 0 && strings.HasSuffix(list, "\x00") {
			if err := checkConfigList(list + "local\x00core.sshCommand\nx\x00"); err == nil {
				t.Errorf("core.sshCommand accepted after %q", list)
			}
		}
	})
}
