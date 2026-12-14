package agentsock

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/aurimasniekis/go-x/sshkey"
)

// Errors returned by this package; match them with errors.Is.
var (
	// ErrNoSigner means [Serve] was given a nil signer.
	ErrNoSigner = errors.New("agentsock: no signer")
	// ErrNoHostKeys means [Serve] was given no usable host keys. ssh runs
	// with strict host key checking, so an agent without pinned keys could
	// never connect anywhere.
	ErrNoHostKeys = errors.New("agentsock: no host keys")
	// ErrReadOnly is what the agent answers to every request that would
	// change it (add, remove, remove all, lock, unlock).
	ErrReadOnly = errors.New("agentsock: agent is signing only")
	// ErrInvalidOption means an option has an unusable value.
	ErrInvalidOption = errors.New("agentsock: invalid option")
	// ErrUnknownKey is what the agent answers to a sign request for a key it does not hold.
	ErrUnknownKey = errors.New("agentsock: unknown key")
)

// Option customizes [Serve].
type Option func(*config) error

type config struct {
	dir    string
	logger *slog.Logger
}

// WithDir sets the directory under which the private 0700 working folder is
// created (default os.TempDir()). An empty dir makes [Serve] return
// [ErrInvalidOption].
func WithDir(dir string) Option {
	return func(c *config) error {
		if dir == "" {
			return fmt.Errorf("%w: empty directory", ErrInvalidOption)
		}
		c.dir = dir
		return nil
	}
}

// WithLogger sets the logger for agent connection errors (default: silent).
// A nil logger makes [Serve] return [ErrInvalidOption].
func WithLogger(l *slog.Logger) Option {
	return func(c *config) error {
		if l == nil {
			return fmt.Errorf("%w: nil logger", ErrInvalidOption)
		}
		c.logger = l
		return nil
	}
}

// Agent is a running signing-only ssh-agent on a private socket. It is safe
// for concurrent use; Close may be called more than once.
type Agent struct {
	dir    string
	sock   string
	known  string
	ln     net.Listener
	srv    *signingAgent
	logger *slog.Logger

	wg     sync.WaitGroup
	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
	stop   func() bool
}

// Serve starts an agent that signs with signer and pins hostKeys. It
// creates a 0700 folder with the socket and a known_hosts file, and serves
// until [Agent.Close] is called or ctx is canceled (cancellation closes
// the agent as Close would).
//
// It returns [ErrNoSigner] for a nil signer, [ErrNoHostKeys] when hostKeys
// has no entry with a key, and [ErrInvalidOption] for a bad option;
// file system and socket errors are wrapped.
func Serve(ctx context.Context, signer ssh.Signer, hostKeys []sshkey.HostKey, opts ...Option) (*Agent, error) {
	if signer == nil {
		return nil, ErrNoSigner
	}
	cfg := config{logger: slog.New(slog.DiscardHandler)}
	for _, o := range opts {
		if err := o(&cfg); err != nil {
			return nil, err
		}
	}
	var known strings.Builder
	for _, h := range hostKeys {
		if l := h.Line(); l != "" {
			known.WriteString(l + "\n")
		}
	}
	if known.Len() == 0 {
		return nil, ErrNoHostKeys
	}
	dir, err := os.MkdirTemp(cfg.dir, "agentsock-")
	if err != nil {
		return nil, fmt.Errorf("agentsock: create folder: %w", err)
	}
	a := &Agent{
		dir: dir, sock: filepath.Join(dir, "agent"), known: filepath.Join(dir, "known_hosts"),
		srv: &signingAgent{signer: signer}, logger: cfg.logger, conns: map[net.Conn]struct{}{},
	}
	if err := os.WriteFile(a.known, []byte(known.String()), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("agentsock: write known_hosts: %w", err)
	}
	if a.ln, err = (&net.ListenConfig{}).Listen(ctx, "unix", a.sock); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("agentsock: listen: %w", err)
	}
	a.wg.Go(a.acceptLoop)
	stop := context.AfterFunc(ctx, func() { _ = a.Close() })
	a.mu.Lock()
	a.stop = stop
	a.mu.Unlock()
	return a, nil
}

func (a *Agent) acceptLoop() {
	for {
		c, err := a.ln.Accept()
		if err != nil {
			a.mu.Lock()
			closed := a.closed
			a.mu.Unlock()
			if !closed && !errors.Is(err, net.ErrClosed) {
				a.logger.Error("agentsock: accept failed, no longer serving", "err", err)
			}
			return
		}
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			_ = c.Close()
			return
		}
		a.conns[c] = struct{}{}
		a.mu.Unlock()
		a.wg.Go(func() {
			defer func() {
				_ = c.Close()
				a.mu.Lock()
				delete(a.conns, c)
				a.mu.Unlock()
			}()
			if err := agent.ServeAgent(a.srv, c); !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				a.logger.Debug("agentsock: connection ended", "err", err)
			}
		})
	}
}

// Socket returns the path of the agent's Unix socket (SSH_AUTH_SOCK for
// clients that use the agent directly).
func (a *Agent) Socket() string { return a.sock }

// Env returns the environment variables to add to a git command so its ssh
// uses only this agent and the pinned host keys: GIT_SSH_VARIANT=ssh and
// GIT_SSH_COMMAND, which runs ssh without a configuration file, with
// IdentityAgent and UserKnownHostsFile pointing into the agent's folder,
// IdentityFile replaced by a path that holds no key (so ssh loads none of
// the default ~/.ssh identities), StrictHostKeyChecking=yes, BatchMode=yes
// and password authentication off. Paths are quoted for both the shell and
// ssh, so folders with spaces, quotes or percent signs work. The returned
// slice is a fresh copy.
func (a *Agent) Env() []string {
	cmd := strings.Join([]string{
		"ssh", "-F", "/dev/null",
		"-o", sshOpt("IdentityAgent", a.sock),
		"-o", sshOpt("IdentityFile", filepath.Join(a.dir, "no-identity")),
		"-o", sshOpt("UserKnownHostsFile", a.known),
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "BatchMode=yes",
		"-o", "PasswordAuthentication=no",
		"-o", "KbdInteractiveAuthentication=no",
	}, " ")
	return []string{"GIT_SSH_VARIANT=ssh", "GIT_SSH_COMMAND=" + cmd}
}

// Close stops serving, disconnects clients and removes the agent's folder.
// It is a lifecycle method with its own bounded work and takes no context.
// The error is always nil; later calls do nothing.
func (a *Agent) Close() error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	stop := a.stop
	for c := range a.conns {
		_ = c.Close()
	}
	a.mu.Unlock()
	if stop != nil {
		stop()
	}
	_ = a.ln.Close()
	a.wg.Wait()
	_ = os.RemoveAll(a.dir)
	return nil
}

// sshOpt returns key=value as one shell word whose value ssh reads as a
// single double-quoted string: backslash and double quote are escaped for
// ssh and a percent sign is doubled so ssh does not expand it as a token.
func sshOpt(key, value string) string {
	v := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%").Replace(value)
	return shellQuote(key + `="` + v + `"`)
}

// shellQuote quotes s for the shell that runs GIT_SSH_COMMAND.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// signingAgent is the agent.ExtendedAgent behind the socket: it lists and
// signs with one key and refuses everything else.
type signingAgent struct{ signer ssh.Signer }

var _ agent.ExtendedAgent = (*signingAgent)(nil)

// List returns the one key the agent signs with.
func (s *signingAgent) List() ([]*agent.Key, error) {
	pub := s.signer.PublicKey()
	return []*agent.Key{{Format: pub.Type(), Blob: pub.Marshal(), Comment: ""}}, nil
}

// Sign signs data with the key, as SignWithFlags with no flags.
func (s *signingAgent) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	return s.SignWithFlags(key, data, 0)
}

// SignWithFlags signs data with the key; flags choose the RSA hash for RSA
// keys (SHA-512, else SHA-256: the SHA-1 ssh-rsa signature is never made).
func (s *signingAgent) SignWithFlags(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	if !bytes.Equal(key.Marshal(), s.signer.PublicKey().Marshal()) {
		return nil, ErrUnknownKey
	}
	if as, ok := s.signer.(ssh.AlgorithmSigner); ok {
		alg := s.signer.PublicKey().Type()
		switch {
		case alg != ssh.KeyAlgoRSA:
		case flags&agent.SignatureFlagRsaSha512 != 0:
			alg = ssh.KeyAlgoRSASHA512
		default:
			alg = ssh.KeyAlgoRSASHA256
		}
		sig, err := as.SignWithAlgorithm(rand.Reader, data, alg)
		if err != nil {
			return nil, fmt.Errorf("agentsock: sign: %w", err)
		}
		return sig, nil
	}
	sig, err := s.signer.Sign(rand.Reader, data)
	if err != nil {
		return nil, fmt.Errorf("agentsock: sign: %w", err)
	}
	return sig, nil
}

// Add always fails with ErrReadOnly.
func (s *signingAgent) Add(agent.AddedKey) error { return ErrReadOnly }

// Remove always fails with ErrReadOnly.
func (s *signingAgent) Remove(ssh.PublicKey) error { return ErrReadOnly }

// RemoveAll always fails with ErrReadOnly.
func (s *signingAgent) RemoveAll() error { return ErrReadOnly }

// Lock always fails with ErrReadOnly.
func (s *signingAgent) Lock([]byte) error { return ErrReadOnly }

// Unlock always fails with ErrReadOnly.
func (s *signingAgent) Unlock([]byte) error { return ErrReadOnly }

// Signers returns the one signer.
func (s *signingAgent) Signers() ([]ssh.Signer, error) { return []ssh.Signer{s.signer}, nil }

// Extension reports that no extension is supported.
func (s *signingAgent) Extension(string, []byte) ([]byte, error) {
	return nil, agent.ErrExtensionUnsupported
}
