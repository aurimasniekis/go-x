// Package agentsock serves one SSH signer from a private, signing-only
// ssh-agent socket, for the git commands of a single operation.
//
// [Serve] creates a fresh 0700 directory holding the agent socket and a
// known_hosts file with the pinned host keys, and serves the signer on the
// socket. [Agent.Env] returns the environment (GIT_SSH_VARIANT and
// GIT_SSH_COMMAND) that makes git's ssh use only that agent, no ssh
// configuration file and only the pinned host keys; [Agent.Close] stops
// serving and removes the directory.
//
// The agent answers list and sign requests for its one key. Add, remove,
// lock and extension requests are refused, and the agent protocol never
// returns private key material, so a client can obtain signatures only
// while the agent is open. Other processes of the same Unix user can reach
// the socket and ask for signatures during that time.
//
// # Concurrency
//
// An [Agent] is safe for concurrent use. The zero Agent is not usable;
// obtain one from [Serve].
package agentsock
