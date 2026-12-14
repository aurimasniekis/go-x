package sshtest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/aurimasniekis/go-x/sshkey"
)

// Option customizes [GitServer].
type Option func(*config)

type config struct {
	push bool
	root string
}

// AllowPush lets authorized clients run git-receive-pack (push). By
// default only git-upload-pack (clone, fetch) is served.
func AllowPush() Option { return func(c *config) { c.push = true } }

// Root confines the repositories a client may name to dir and below. A
// path already inside dir is used as is; any other path is taken relative
// to dir, so "/repo.git" names dir/repo.git. Symbolic links are resolved
// before the check, and a path that leaves dir (through "..", a link or
// otherwise) is refused with exit status 128 and a message on the client's
// stderr. A relative dir is made absolute first. Without Root, any path is
// served, except one that starts with "-".
func Root(dir string) Option { return func(c *config) { c.root = dir } }

// GitServer starts an SSH git host on 127.0.0.1 and returns its
// "127.0.0.1:port" address and the known_hosts line that pins its host key
// (as [sshkey.KnownHostLine] formats it). A client authenticates with any
// public key for which allow returns true; allow is called concurrently and
// may be nil to reject everyone. The server stops, closing its
// connections, at test cleanup. It fails the test if it cannot listen.
func GitServer(tb testing.TB, allow func(ssh.PublicKey) bool, opts ...Option) (addr, knownHost string) {
	tb.Helper()
	var cfg config
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.root != "" {
		abs, err := filepath.Abs(cfg.root)
		if err == nil {
			abs, err = filepath.EvalSymlinks(abs)
		}
		if err != nil {
			tb.Fatalf("sshtest: root %q: %v", cfg.root, err)
		}
		cfg.root = abs
	}
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	hostKey, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		tb.Fatal(err)
	}
	sc := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if allow != nil && allow(k) {
			return &ssh.Permissions{}, nil
		}
		return nil, errUnknownKey
	}}
	sc.AddHostKey(hostKey)
	ln, err := (&net.ListenConfig{}).Listen(tb.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	ctx := tb.Context() // canceled before cleanups run: stops git still running
	s := &server{cfg: cfg, sc: sc, conns: map[net.Conn]struct{}{}}
	s.wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if !s.track(c) {
				_ = c.Close()
				return
			}
			s.wg.Go(func() { s.serve(ctx, c) })
		}
	})
	tb.Cleanup(func() {
		_ = ln.Close()
		s.closeAll()
		s.wg.Wait()
	})
	addr = ln.Addr().String()
	return addr, sshkey.KnownHostLine(addr, hostKey.PublicKey())
}

// NewKey returns a fresh Ed25519 client key: its OpenSSH PEM private key
// and a signer (whose PublicKey is what a server's allow function
// compares). It fails the test on error.
func NewKey(tb testing.TB) (privatePEM []byte, signer ssh.Signer) {
	tb.Helper()
	p, err := sshkey.Generate("test")
	if err != nil {
		tb.Fatal(err)
	}
	signer, err = ssh.ParsePrivateKey(p.PrivatePEM)
	if err != nil {
		tb.Fatal(err)
	}
	return p.PrivatePEM, signer
}

type server struct {
	cfg    config
	sc     *ssh.ServerConfig
	wg     sync.WaitGroup
	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
}

func (s *server) track(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.conns[c] = struct{}{}
	return true
}

func (s *server) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for c := range s.conns {
		_ = c.Close()
	}
}

func (s *server) serve(ctx context.Context, c net.Conn) {
	defer func() { _ = c.Close() }()
	conn, chans, reqs, err := ssh.NewServerConn(c, s.sc)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "session only")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			return
		}
		s.wg.Go(func() { s.session(ctx, ch, creqs) })
	}
}

func (s *server) session(ctx context.Context, ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer func() { _ = ch.Close() }()
	for r := range reqs {
		if r.Type != "exec" {
			_ = r.Reply(false, nil)
			continue
		}
		line, ok := execCommand(r.Payload)
		if !ok {
			_ = r.Reply(false, nil)
			return
		}
		sub := ""
		switch prog, arg, _ := strings.Cut(line, " "); {
		case prog == "git-upload-pack":
			sub = "upload-pack"
			line = arg
		case prog == "git-receive-pack" && s.cfg.push:
			sub = "receive-pack"
			line = arg
		default:
			_ = r.Reply(false, nil)
			return
		}
		_ = r.Reply(true, nil)
		path, err := s.resolve(unquote(line))
		if err != nil {
			_, _ = fmt.Fprintf(ch.Stderr(), "sshtest: %v\n", err)
			exit(ch, 128)
			return
		}
		cmd := exec.CommandContext(ctx, "git", sub, "--", path)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = ch, ch, ch.Stderr()
		code := uint32(0)
		if err := cmd.Run(); err != nil {
			code = 1
		}
		exit(ch, code)
		return
	}
}

func exit(ch ssh.Channel, code uint32) {
	st := make([]byte, 4)
	binary.BigEndian.PutUint32(st, code)
	_, _ = ch.SendRequest("exit-status", false, st)
}

// execCommand decodes the string payload of an "exec" request.
func execCommand(payload []byte) (string, bool) {
	if len(payload) < 4 {
		return "", false
	}
	n := binary.BigEndian.Uint32(payload)
	if uint64(n) > uint64(len(payload)-4) {
		return "", false
	}
	return string(payload[4 : 4+n]), true
}

// unquote undoes the single quoting git applies to the repository path.
func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		s = s[1 : len(s)-1]
	}
	return strings.ReplaceAll(s, `'\''`, "'")
}

// errEmptyPath is returned for an empty repository path.
var errEmptyPath = errors.New("empty repository path")

var errUnknownKey = errors.New("unknown key")

// errOutside is returned for a path that leaves the configured root.
var errOutside = errors.New("path is outside the server root")

var errOption = errors.New("repository path looks like an option")

// resolve returns the path git should serve, applying the root, if any.
func (s *server) resolve(p string) (string, error) {
	if p == "" {
		return "", errEmptyPath
	}
	if s.cfg.root == "" {
		if strings.HasPrefix(p, "-") {
			return "", errOption
		}
		return p, nil
	}
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) || !within(s.cfg.root, p) {
		p = filepath.Join(s.cfg.root, p) // "/repo.git" names root/repo.git
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("repository not found or %w", errOutside)
	}
	if !within(s.cfg.root, resolved) {
		return "", errOutside
	}
	return resolved, nil
}

// within reports whether path is root or lies below it (both cleaned).
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
