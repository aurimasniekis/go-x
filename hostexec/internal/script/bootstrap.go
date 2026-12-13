// Package script builds the shell scripts that hostexec runs on SSH and
// container targets, and parses the markers they print.
//
// A remote command starts with a fixed bootstrap that carries no data: it
// reads a length-prefixed script from stdin and evaluates it. The script
// sets the positional parameters (marker, directory, names to unset,
// program arguments), exports the environment and runs [Wrapper], which
// prints the marker on stdout and a status line on stderr before it execs
// the program. Everything the program reads from stdin after that is the
// caller's data.
package script

import (
	"bytes"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/hostexec/internal/shquote"
)

// Bootstrap is the command line a POSIX /bin/sh runs on the target. It
// reads a decimal length and a newline from stdin, then exactly that many
// bytes, and evaluates them. dd reads one byte at a time, so the rest of
// stdin is left for the program. It contains no single quotes and no
// backslashes, so it survives being wrapped by [Login].
const Bootstrap = `IFS= read -r n && s=$(dd bs=1 count="$n" 2>/dev/null) && eval "$s"`

// Login is Bootstrap prefixed so that any login shell, POSIX or not (csh,
// fish), hands it to /bin/sh. SSH sends this as the remote command.
const Login = `exec /bin/sh -c '` + Bootstrap + `'`

// Wrapper runs after the positional parameters have been set to: marker,
// working directory ("" for none), the number of names to unset, those
// names, then the program and its arguments.
//
// On failure it prints "<marker> nodir", "<marker> chdir" or
// "<marker> notfound" on stderr and exits. Otherwise it prints the marker
// on stdout and "<marker> pid <pid>" on stderr, then execs the program, so
// the program keeps the shell's PID.
//
// The program is looked up on PATH only, as exec does: a shell builtin or
// keyword such as "cd" is not found. Its own variables start with "_hx_";
// it unsets them before exec.
const Wrapper = `_hx_m=$1 _hx_d=$2 _hx_n=$3
shift 3
while [ "$_hx_n" -gt 0 ]; do command unset "$1" 2>/dev/null; shift; _hx_n=$((_hx_n - 1)); done
if [ -n "$_hx_d" ]; then
	[ -d "$_hx_d" ] || { printf '%s nodir\n' "$_hx_m" >&2; exit 126; }
	cd "$_hx_d" || { printf '%s chdir\n' "$_hx_m" >&2; exit 126; }
fi
_hx_f=
case $1 in
*/*) [ -f "$1" ] && [ -x "$1" ] && _hx_f=1 ;;
*)
	set -f; _hx_i=$IFS; IFS=:
	for _hx_e in ${PATH-/usr/bin:/bin}; do
		[ -f "${_hx_e:-.}/$1" ] && [ -x "${_hx_e:-.}/$1" ] && { _hx_f=1; break; }
	done
	IFS=$_hx_i; set +f ;;
esac
[ -n "$_hx_f" ] || { printf '%s notfound\n' "$_hx_m" >&2; exit 127; }
printf '%s\n' "$_hx_m"
printf '%s pid %s\n' "$_hx_m" "$$" >&2
unset _hx_m _hx_d _hx_n _hx_f _hx_i _hx_e
exec "$@"
`

// Spec describes one program to run through [Wrapper].
type Spec struct {
	Marker string   // random token printed before the program starts
	Dir    string   // working directory; "" keeps the shell's
	Unset  []string // variable names removed from the environment
	Env    []string // "NAME=value" entries to export; names are valid
	Args   []string // program and arguments; Args[0] is non-empty
}

// Build returns the framed script for spec: its length in decimal, a
// newline, then the script itself, ready to be written to the stdin of
// [Bootstrap]. The caller has validated every string (no NUL, valid names).
func Build(spec Spec) []byte {
	var b strings.Builder
	b.WriteString("set --")
	for _, w := range append([]string{spec.Marker, spec.Dir, strconv.Itoa(len(spec.Unset))}, spec.Unset...) {
		b.WriteByte(' ')
		b.WriteString(shquote.Arg(w))
	}
	for _, w := range spec.Args {
		b.WriteByte(' ')
		b.WriteString(shquote.Arg(w))
	}
	b.WriteByte('\n')
	for _, kv := range spec.Env {
		name, value, _ := strings.Cut(kv, "=")
		b.WriteString("export ")
		b.WriteString(name)
		b.WriteByte('=')
		b.WriteString(shquote.Arg(value))
		b.WriteByte('\n')
	}
	b.WriteString(Wrapper)
	return Frame(b.String())
}

// Frame prefixes script with its length and a newline, the format that
// [Bootstrap] reads.
func Frame(script string) []byte {
	var buf bytes.Buffer
	buf.Grow(len(script) + 12)
	buf.WriteString(strconv.Itoa(len(script)))
	buf.WriteByte('\n')
	buf.WriteString(script)
	return buf.Bytes()
}
