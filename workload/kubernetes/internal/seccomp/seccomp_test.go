package seccomp_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/seccomp"
)

// The profile is the one that workload/docker brings, wherever both are.
func TestSameSourceAsDocker(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"default.json", "LICENSE"} {
		theirs, err := os.ReadFile("../../../docker/seccomp/" + name)
		if errors.Is(err, fs.ErrNotExist) {
			t.Skip("workload/docker is not beside this module")
		}
		if err != nil {
			t.Fatal(err)
		}
		ours, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(ours, theirs) {
			t.Errorf("%s differs from that of workload/docker: copy it and update the constants", name)
		}
	}
}

type profile struct {
	Architectures []string
	Syscalls      []struct {
		Names    []string
		Action   string
		ErrnoRet int
		Args     []struct {
			Index int
			Value uint64
			Op    string
		}
		Includes, Excludes any
	}
}

// allowed are the rules of a profile that allow name.
func (p profile) allowed(name string) (rules int, unconditional bool) {
	for _, r := range p.Syscalls {
		if r.Action == "SCMP_ACT_ALLOW" && slices.Contains(r.Names, name) {
			rules++
			unconditional = unconditional || len(r.Args) == 0
		}
	}
	return rules, unconditional
}

func TestProfile(t *testing.T) {
	t.Parallel()
	for arch, first := range map[string]string{"amd64": "SCMP_ARCH_X86_64", "arm64": "SCMP_ARCH_AARCH64"} {
		t.Run(arch, func(t *testing.T) {
			t.Parallel()
			content, err := seccomp.Profile(arch)
			if err != nil {
				t.Fatal(err)
			}
			var p profile
			if err := json.Unmarshal(content, &p); err != nil {
				t.Fatal(err)
			}
			if p.Architectures[0] != first {
				t.Errorf("architectures %v", p.Architectures)
			}
			// No rule that the runtime would take without its condition: what
			// needs a capability is not allowed.
			for _, name := range []string{"bpf", "mount", "setns", "unshare", "open_by_handle_at", "reboot", "socketcall", "io_uring_setup"} {
				if n, _ := p.allowed(name); n != 0 {
					t.Errorf("%s is allowed by %d rules", name, n)
				}
			}
			if _, unconditional := p.allowed("clone"); unconditional {
				t.Error("clone is allowed with any flags")
			}
			if n, unconditional := p.allowed("socket"); n == 0 || unconditional {
				t.Errorf("socket: %d rules, unconditional %v", n, unconditional)
			}
			if n, _ := p.allowed("read"); n != 1 {
				t.Error("read is not allowed")
			}
			if n, _ := p.allowed("arch_prctl"); (n == 1) != (arch == "amd64") {
				t.Errorf("arch_prctl: %d rules", n)
			}
			last := p.Syscalls[len(p.Syscalls)-1]
			if !slices.Equal(last.Names, []string{"socketcall"}) || last.Action != "SCMP_ACT_ERRNO" || last.ErrnoRet != 38 {
				t.Errorf("socketcall: %+v", last)
			}
			for _, r := range p.Syscalls {
				if r.Includes != nil || r.Excludes != nil {
					t.Fatalf("a condition is left: %+v", r)
				}
			}
		})
	}
	if _, err := seccomp.Profile("riscv64"); !errors.Is(err, seccomp.ErrArch) {
		t.Errorf("riscv64: %v", err)
	}
}
