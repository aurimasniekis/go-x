package gitexec

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// ErrInvalidRemote is returned by [ParseRemote] for a repository address
// that must not be given to git. The wrapped message says why and never
// repeats the address, which may carry credentials.
var ErrInvalidRemote = errors.New("gitexec: invalid remote")

var (
	// reHelper is git's remote-helper syntax (<transport>::<address>), which
	// runs a program (ext::, fd:: and others).
	reHelper = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*::`)
	// reSCP is git's scp-like SSH syntax: [user@]host:path, with no slash
	// before the first colon.
	reSCP = regexp.MustCompile(`^(?:([A-Za-z0-9._~-]+)@)?([A-Za-z0-9.-]+|\[[0-9A-Fa-f:.]+\]):([^:].*)$`)
)

// Remote is a parsed repository address.
type Remote struct {
	// Scheme is the lower-cased URL scheme ("https", "ssh", "http", "git",
	// "file", "git+ssh", "ssh+git"), "scp" for the scp-like form
	// (git@host:org/repo.git) and "" for a local path.
	Scheme string
	// User is the SSH user name, empty otherwise. A remote never carries a
	// password.
	User string
	// Host is the host name without port or brackets; empty for a local path
	// and some file URLs.
	Host string
	// Port is the port of a URL, or empty.
	Port string
	// Path is the repository path on the host, or the local path.
	Path string

	raw string
}

// SSH reports whether the remote is reached over SSH.
func (r Remote) SSH() bool { return IsSSH(r.raw) }

// String returns the address as [RedactURL] shows it, without credentials.
func (r Remote) String() string { return RedactURL(r.raw) }

// RemoteOption configures [ParseRemote].
type RemoteOption func(*remoteConfig)

type remoteConfig struct{ local bool }

// AllowLocal also accepts the transports meant for development and tests:
// http://, git:// and file:// URLs and absolute paths.
func AllowLocal() RemoteOption { return func(c *remoteConfig) { c.local = true } }

// ParseRemote checks a repository's clone address and splits it. Accepted
// are https:// and ssh:// URLs (also git+ssh and ssh+git) and scp-like SSH
// addresses (git@host:org/repo.git); with [AllowLocal] also http://, git://
// and file:// URLs and absolute paths. Refused, with an error that matches
// [ErrInvalidRemote] and never contains the address: credentials in the URL
// (an SSH user name alone is fine), git's remote-helper syntax such as
// ext:: (it runs programs), values that start with "-" or have a host that
// does (option injection into ssh), whitespace or control characters, a
// query or fragment, a missing host and addresses longer than 2000 bytes.
func ParseRemote(raw string, opts ...RemoteOption) (Remote, error) {
	var c remoteConfig
	for _, o := range opts {
		o(&c)
	}
	bad := func(format string, args ...any) (Remote, error) {
		return Remote{}, fmt.Errorf("%w: %s", ErrInvalidRemote, fmt.Sprintf(format, args...))
	}
	switch {
	case raw == "":
		return bad("address is empty")
	case len(raw) > 2000:
		return bad("address is longer than 2000 characters")
	case strings.IndexFunc(raw, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0:
		return bad("address has whitespace or control characters")
	case strings.HasPrefix(raw, "-"):
		return bad("address starts with -")
	case reHelper.MatchString(raw):
		return bad("remote helpers (transport::address) run programs")
	}
	if strings.HasPrefix(raw, "/") {
		if !c.local {
			return bad("local paths are not allowed")
		}
		return Remote{Path: raw, raw: raw}, nil
	}
	if i := strings.Index(raw, "://"); i > 0 {
		return parseURL(raw, c, bad)
	}
	if !strings.Contains(raw, "/") || strings.Index(raw, ":") < strings.Index(raw, "/") {
		if m := reSCP.FindStringSubmatch(raw); m != nil {
			if strings.HasPrefix(m[2], "-") {
				return bad("host starts with -")
			}
			return Remote{Scheme: "scp", User: m[1], Host: strings.Trim(m[2], "[]"), Path: m[3], raw: raw}, nil
		}
	}
	return bad("not an https:// or ssh:// URL or an scp-like address such as git@host:org/repo.git")
}

func parseURL(raw string, c remoteConfig, bad func(string, ...any) (Remote, error)) (Remote, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return bad("not a valid URL")
	}
	scheme := strings.ToLower(u.Scheme)
	ssh := false
	switch scheme {
	case "https":
	case "ssh", "git+ssh", "ssh+git":
		ssh = true
	case "http", "git", "file":
		if !c.local {
			return bad("%s:// is not allowed", scheme)
		}
	default:
		return bad("unsupported scheme %s://", scheme)
	}
	r := Remote{Scheme: scheme, Host: u.Hostname(), Port: u.Port(), Path: u.Path, raw: raw}
	if u.User != nil {
		_, hasPassword := u.User.Password()
		if hasPassword || !ssh {
			return bad("address has credentials")
		}
		r.User = u.User.Username()
		if strings.HasPrefix(r.User, "-") {
			return bad("user starts with -")
		}
	}
	if scheme != "file" && r.Host == "" {
		return bad("address has no host")
	}
	if strings.HasPrefix(r.Host, "-") {
		return bad("host starts with -")
	}
	if u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return bad("address has a query or fragment")
	}
	return r, nil
}

// RedactURL removes what must not be shown or logged from a repository
// address: the user information of a URL (an SSH user name without a
// password stays, it is not a credential and the URL does not work without
// it) and any query string or fragment. Text that is not a URL, such as an
// scp-like address, is returned unchanged.
func RedactURL(raw string) string {
	if !strings.Contains(raw, "://") {
		// git reads user:secret@host:path as an scp-like address; drop the
		// credentials that Go's parser would take for a scheme.
		if i := strings.IndexByte(raw, '@'); i > 0 {
			if u, _, ok := strings.Cut(raw[:i], ":"); ok && u != "" && !strings.Contains(raw[:i], "/") {
				return raw[i+1:]
			}
		}
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return raw
	}
	changed := false
	if u.User != nil {
		if _, hasPassword := u.User.Password(); hasPassword || !IsSSH(raw) {
			u.User = nil
			changed = true
		}
	}
	if u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = "", "", "", false
		changed = true
	}
	if !changed {
		return raw
	}
	return u.String()
}

// IsSSH reports whether a repository address uses SSH (an ssh://, git+ssh://
// or ssh+git:// URL, or the scp-like form), the only kind an SSH key applies
// to. It does not validate the address; see [ParseRemote].
func IsSSH(raw string) bool {
	if i := strings.Index(raw, "://"); i > 0 {
		switch strings.ToLower(raw[:i]) {
		case "ssh", "git+ssh", "ssh+git":
			return true
		}
		return false
	}
	return reSCP.MatchString(raw)
}
