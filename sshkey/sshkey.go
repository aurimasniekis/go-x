package sshkey

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Errors returned by this package; match them with errors.Is.
var (
	// ErrAuthorizedKey means text is not a valid authorized_keys line.
	ErrAuthorizedKey = errors.New("sshkey: invalid authorized_keys line")
	// ErrKnownHosts means known_hosts text has a line that is not a valid
	// entry (host list, key type, base64 key).
	ErrKnownHosts = errors.New("sshkey: invalid known_hosts entry")
	// ErrLimit means known_hosts text exceeds its [Limits].
	ErrLimit = errors.New("sshkey: known_hosts over limit")
	// ErrInvalidOption means an option has an unusable value.
	ErrInvalidOption = errors.New("sshkey: invalid option")
)

// Pair is a generated key pair.
type Pair struct {
	// PrivatePEM is the private key in OpenSSH PEM form
	// ("-----BEGIN OPENSSH PRIVATE KEY-----"), carrying the comment.
	PrivatePEM []byte
	// Authorized is the public key as one authorized_keys line, followed by
	// the comment when there is one.
	Authorized string
	// Fingerprint is the public key's SHA256 fingerprint ("SHA256:...").
	Fingerprint string
}

// GenerateOption customizes [Generate].
type GenerateOption func(*generateConfig) error

type generateConfig struct{ rand io.Reader }

// WithRand sets the entropy source (default crypto/rand.Reader). It is meant
// for deterministic tests; r must supply cryptographic randomness otherwise.
// A nil r makes [Generate] return [ErrInvalidOption].
func WithRand(r io.Reader) GenerateOption {
	return func(c *generateConfig) error {
		if r == nil {
			return fmt.Errorf("%w: nil entropy source", ErrInvalidOption)
		}
		c.rand = r
		return nil
	}
}

// Generate creates an Ed25519 key pair. The comment (which may be empty)
// is stored in the PEM and appended to the authorized_keys line; it must
// not contain a line break, or Generate returns [ErrAuthorizedKey]. It
// returns [ErrInvalidOption] for a bad option and the entropy source's
// error if it fails. Generate is safe for concurrent use.
func Generate(comment string, opts ...GenerateOption) (Pair, error) {
	cfg := generateConfig{rand: rand.Reader}
	for _, o := range opts {
		if err := o(&cfg); err != nil {
			return Pair{}, err
		}
	}
	if strings.ContainsAny(comment, "\r\n") {
		return Pair{}, fmt.Errorf("%w: comment contains a line break", ErrAuthorizedKey)
	}
	_, priv, err := ed25519.GenerateKey(cfg.rand)
	if err != nil {
		return Pair{}, fmt.Errorf("sshkey: generate key: %w", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return Pair{}, fmt.Errorf("sshkey: wrap key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return Pair{}, fmt.Errorf("sshkey: marshal private key: %w", err)
	}
	pub := signer.PublicKey()
	authorized := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	if comment != "" {
		authorized += " " + comment
	}
	return Pair{
		PrivatePEM:  pem.EncodeToMemory(block),
		Authorized:  authorized,
		Fingerprint: ssh.FingerprintSHA256(pub),
	}, nil
}

// Fingerprint returns the SHA256 fingerprint ("SHA256:...") of the first
// public key in an authorized_keys line. It returns an error wrapping
// [ErrAuthorizedKey] when the text does not parse. Options in the line
// (such as from="...") are accepted and ignored.
func Fingerprint(authorized string) (string, error) {
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(authorized))
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrAuthorizedKey, err)
	}
	return ssh.FingerprintSHA256(k), nil
}

// KnownHostLine formats the known_hosts line that pins pub for addr, which
// is a host or "host:port" (a non-standard port is written as
// "[host]:port", as OpenSSH expects). The line has no trailing newline.
// Hosts are written in plain text, not hashed. It returns the empty string
// when addr is empty or holds whitespace, a comma or a control character,
// so a hostile addr cannot add entries. It is safe for concurrent use.
func KnownHostLine(addr string, pub ssh.PublicKey) string {
	if !validHost(addr) {
		return ""
	}
	return knownhosts.Line([]string{knownhosts.Normalize(addr)}, pub)
}
