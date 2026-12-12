package script

// Exit codes that the file-operation scripts use to report well-known
// conditions. Any other non-zero code is a failure described on stderr.
const (
	ExitNotExist = 103 // the path, or its parent, does not exist
	ExitExist    = 104 // the path already exists
	ExitNotDir   = 105 // a path component is not a directory
	ExitIsDir    = 106 // the path is a directory where a file is needed
)

// The scripts below run as "/bin/sh -c SCRIPT hostexec ARGS...". Every
// path argument is absolute and cleaned, so no argument can be mistaken
// for an option. They never use "set -e"; each step checks its result.
//
// Tools whose failure the caller classifies from standard error (a
// trailing "Permission denied" or "Operation not permitted") run with
// LC_ALL=C, so that the message is not translated. tar does not: in the C
// locale GNU tar may mangle non-ASCII names.

// MkdirTemp creates the directory $2 inside $1, or inside $TMPDIR (else
// /tmp) when $1 is empty, and prints its path. The caller picks the random
// name and retries on [ExitExist].
const MkdirTemp = `umask 077
d=${1:-${TMPDIR:-/tmp}}
case $d in /*) ;; *) d=/tmp ;; esac
d=${d%/}
[ -d "${d:-/}" ] || exit 103
p=$d/$2
if mkdir "$p" 2>/dev/null; then printf '%s\n' "$p"; exit 0; fi
[ -e "$p" ] && exit 104
LC_ALL=C mkdir "$p" || exit 1
printf '%s\n' "$p"
`

// MkdirAll creates $1 and any missing parents with umask $2.
const MkdirAll = `if [ -e "$1" ]; then [ -d "$1" ] && exit 0; exit 105; fi
umask "$2"
LC_ALL=C mkdir -p "$1" || exit 1
`

// WriteFile atomically replaces $1 with stdin, mode $2; $3 is the expected
// size in bytes.
const WriteFile = `umask 077
f=$1 d=${1%/*}
[ -d "${d:-/}" ] || { [ -e "$d" ] && exit 105; exit 103; }
[ -d "$f" ] && exit 106
t=$(LC_ALL=C mktemp "$d/.hostexec.XXXXXXXXXX") || exit 1
trap 'rm -f "$t"' EXIT
cat >"$t" || exit 1
[ "$(($(wc -c <"$t")))" -eq "$3" ] || { echo "short write" >&2; exit 1; }
LC_ALL=C chmod "$2" "$t" || exit 1
LC_ALL=C mv -f "$t" "$f" || exit 1
`

// WriteFS creates directory $1 (which must not exist), mode $2, from the
// tar stream on stdin. It extracts into a private sibling and renames it
// into place, so readers never see a partial tree. If someone creates $1
// first, mv would put the sibling inside it; that is detected and undone.
const WriteFS = `umask 077
d=$1 p=${1%/*}
{ [ -e "$d" ] || [ -L "$d" ]; } && exit 104
[ -d "${p:-/}" ] || { [ -e "$p" ] && exit 105; exit 103; }
t=$(LC_ALL=C mktemp -d "$p/.hostexec.XXXXXXXXXX") || exit 1
trap 'rm -rf "$t"' EXIT
(umask 0 && tar -x -o -m -f - -C "$t") || exit 1
LC_ALL=C chmod "$2" "$t" || exit 1
LC_ALL=C mv "$t" "$d" || exit 1
b=${t##*/}
if [ -e "$d/$b" ]; then rm -rf "$d/$b"; exit 104; fi
`

// ReadFile copies $1 to stdout.
const ReadFile = `[ -e "$1" ] || exit 103
[ -d "$1" ] && exit 106
LC_ALL=C exec cat "$1"
`

// RemoveAll removes $1 and everything below it.
const RemoveAll = `LC_ALL=C exec rm -rf "$1"
`

// Remove removes the file or empty directory $1; a missing path is fine.
const Remove = `if [ -d "$1" ] && [ ! -L "$1" ]; then LC_ALL=C exec rmdir "$1"; fi
{ [ -e "$1" ] || [ -L "$1" ]; } || exit 0
LC_ALL=C exec rm -f "$1"
`

// RealPath prints $1 with every symbolic link resolved.
const RealPath = `p=$1
[ -e "$p" ] || exit 103
n=0
while [ -L "$p" ]; do
	n=$((n + 1)); [ "$n" -le 40 ] || { echo "too many levels of symbolic links" >&2; exit 1; }
	l=$(LC_ALL=C readlink "$p" && printf x) || exit 1
	l=${l%?x}
	case $l in /*) p=$l ;; *) p=${p%/*}/$l ;; esac
done
if [ -d "$p" ]; then cd -P "$p" || exit 1; pwd -P; exit; fi
d=${p%/*}
cd -P "${d:-/}" || exit 1
r=$(pwd -P && printf x) || exit 1
r=${r%?x}
printf '%s\n' "${r%/}/${p##*/}"
`

// LookPath prints the absolute path of the executable $1, searching the
// absolute directories of $PATH unless $1 contains a slash.
const LookPath = `case $1 in */*) [ -f "$1" ] && [ -x "$1" ] && { printf '%s\n' "$1"; exit 0; }; exit 103 ;; esac
set -f
IFS=:
for d in $PATH; do
	case $d in /*) ;; *) continue ;; esac
	if [ -f "$d/$1" ] && [ -x "$d/$1" ]; then printf '%s\n' "${d%/}/$1"; exit 0; fi
done
exit 103
`

// Kill sends signal $1 (a name such as TERM) to the process group $2, or
// to the process $2 if it leads no group.
const Kill = `kill -s "$1" -- "-$2" 2>/dev/null || kill -s "$1" "$2" 2>/dev/null || exit 103
`

// SocketExists succeeds if $1 is a Unix socket.
const SocketExists = `[ -S "$1" ] || exit 103
`
