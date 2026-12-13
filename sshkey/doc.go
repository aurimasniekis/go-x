// Package sshkey creates and checks the SSH key material that git
// automation needs: Ed25519 key pairs, authorized_keys fingerprints and
// pinned known_hosts text.
//
// # Entry points
//
// [Generate] returns a [Pair]: the private key in OpenSSH PEM form (readable
// by [golang.org/x/crypto/ssh.ParsePrivateKey]), its authorized_keys line
// and its SHA256 fingerprint. [Fingerprint] computes the fingerprint of an
// authorized_keys line. [ParseKnownHosts] validates untrusted known_hosts
// text against [Limits] and returns its entries as [HostKey] values;
// [KnownHostLine] formats one pinned host key.
//
// The sub-packages build on these:
//
//   - sshkey/agentsock serves a signer from a private, signing-only
//     ssh-agent socket and produces the GIT_SSH_COMMAND that uses it, so a
//     private key never touches the disk or the git command line.
//   - sshkey/sshtest is an SSH git host for tests: it serves
//     git-upload-pack (and, on request, git-receive-pack) to chosen keys.
//
// # Errors
//
// [ErrKnownHosts] and [ErrLimit] (from [ParseKnownHosts]) and
// [ErrAuthorizedKey] (from [Fingerprint]) can be matched with errors.Is.
//
// # Concurrency
//
// Every function is stateless and safe for concurrent use; values it
// returns are plain data that callers own.
package sshkey
