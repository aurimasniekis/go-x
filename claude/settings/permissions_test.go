package settings_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
)

func TestParsePermissionRule(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		in       string
		wantErr  bool
		wantTool string
		wantSpec string
		hasSpec  bool
	}{
		{name: "bare tool", in: "Bash", wantTool: "Bash"},
		{name: "specifier", in: "Bash(git push *)", wantTool: "Bash", wantSpec: "git push *", hasSpec: true},
		{name: "nested parens", in: "Bash(echo (hi))", wantTool: "Bash", wantSpec: "echo (hi)", hasSpec: true},
		{name: "absolute path", in: "Read(//etc/**)", wantTool: "Read", wantSpec: "//etc/**", hasSpec: true},
		{name: "mcp tool", in: "mcp__github__get_issue", wantTool: "mcp__github__get_issue"},
		{name: "mcp glob", in: "mcp__github__*", wantTool: "mcp__github__*"},
		{name: "empty specifier", in: "Bash()", wantTool: "Bash", hasSpec: true},
		{name: "empty", in: "", wantErr: true},
		{name: "no tool", in: "(x)", wantErr: true},
		{name: "trailing text", in: "Bash(x) y", wantErr: true},
		{name: "unclosed", in: "Bash(x", wantErr: true},
		{name: "space in tool", in: "Ba sh", wantErr: true},
		{name: "newline", in: "Bash(a\nb)", wantErr: true},
		{name: "closing paren in tool", in: "Bash)", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, err := settings.ParsePermissionRule(tt.in)
			if tt.wantErr {
				if !errors.Is(err, settings.ErrRuleSyntax) {
					t.Fatalf("ParsePermissionRule(%q) error = %v, want ErrRuleSyntax", tt.in, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParsePermissionRule(%q): %v", tt.in, err)
			}
			if r.Tool() != tt.wantTool {
				t.Errorf("Tool() = %q, want %q", r.Tool(), tt.wantTool)
			}
			spec, ok := r.Specifier()
			if spec != tt.wantSpec || ok != tt.hasSpec {
				t.Errorf("Specifier() = %q, %v, want %q, %v", spec, ok, tt.wantSpec, tt.hasSpec)
			}
		})
	}
}

func TestNewPermissionRule(t *testing.T) {
	t.Parallel()
	if got := settings.NewPermissionRule("Bash", ""); got != "Bash" {
		t.Errorf("NewPermissionRule(Bash, \"\") = %q", got)
	}
	if got := settings.NewPermissionRule("Edit", "//srv/**"); got != "Edit(//srv/**)" {
		t.Errorf("NewPermissionRule(Edit, //srv/**) = %q", got)
	}
}

func TestPermissionsJSON(t *testing.T) {
	t.Parallel()
	in := `{"allow":["Bash(ls)"],"defaultMode":"plan","disableAutoMode":"disable","denyInsteadOfPrompting":false}`
	var p settings.Permissions
	if err := json.Unmarshal([]byte(in), &p); err != nil {
		t.Fatal(err)
	}
	if p.DefaultMode != settings.ModePlan || len(p.Allow) != 1 || p.DenyInsteadOfPrompting == nil || *p.DenyInsteadOfPrompting {
		t.Fatalf("decoded %+v", p)
	}
	if string(p.Extra["disableAutoMode"]) != `"disable"` {
		t.Fatalf("Extra = %v", p.Extra)
	}
	out, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"allow":["Bash(ls)"],"defaultMode":"plan","denyInsteadOfPrompting":false,"disableAutoMode":"disable"}`
	if string(out) != want {
		t.Fatalf("Marshal = %s, want %s", out, want)
	}
	if err := json.Unmarshal([]byte(`[]`), &p); !errors.Is(err, settings.ErrSyntax) {
		t.Fatalf("Unmarshal([]) = %v, want ErrSyntax", err)
	}
}

func TestProblems(t *testing.T) {
	t.Parallel()
	a := &settings.ValidationError{Path: "a", Err: settings.ErrConflict}
	b := &settings.ValidationError{Err: settings.ErrPath}
	err := fmt.Errorf("wrapped: %w", errors.Join(a, errors.Join(b, errors.New("other"))))
	got := settings.Problems(err)
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("Problems = %v", got)
	}
	if settings.Problems(nil) != nil {
		t.Fatal("Problems(nil) != nil")
	}
	if !errors.Is(a, settings.ErrInvalid) || !errors.Is(a, settings.ErrConflict) {
		t.Fatal("ValidationError does not unwrap to ErrInvalid and Err")
	}
	if a.Error() != "a: "+settings.ErrConflict.Error() || b.Error() != settings.ErrPath.Error() {
		t.Fatalf("Error() = %q, %q", a.Error(), b.Error())
	}
}

// FuzzParsePermissionRule checks that ParsePermissionRule never panics and
// that accepted rules split and rebuild to themselves.
func FuzzParsePermissionRule(f *testing.F) {
	for _, s := range []string{"Bash", "Bash(git *)", "Read(//x/**)", "mcp__a__b", "Bash(", "(x)", "A(b)c", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r, err := settings.ParsePermissionRule(s)
		if err != nil {
			if !errors.Is(err, settings.ErrRuleSyntax) {
				t.Fatalf("error %v does not wrap ErrRuleSyntax", err)
			}
			return
		}
		spec, ok := r.Specifier()
		rebuilt := settings.NewPermissionRule(r.Tool(), spec)
		if ok && spec == "" {
			rebuilt += "()"
		}
		if rebuilt != r {
			t.Fatalf("rebuilt %q from %q", rebuilt, r)
		}
	})
}
