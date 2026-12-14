// Package gitexec runs the git command line safely in repositories that an
// untrusted agent can write to, .git included.
//
// A repository's own files can make git run programs: hooks, fsmonitor,
// filter and merge drivers, external diff, pagers, SSH commands, credential
// helpers, includes and URL rewriting. gitexec removes that surface in three
// layers:
//
//   - The environment is built from scratch: no inherited GIT_* variables,
//     no system or global configuration, no prompts, and HOME and
//     XDG_CONFIG_HOME point at a private empty folder, never at the
//     repository.
//   - Options are forced on every call: core.hooksPath=/dev/null,
//     core.fsmonitor=false, no ext or fd transports, no submodule recursion,
//     no node-wide ignore or attributes files, no automatic housekeeping
//     that outlives the call.
//   - [Git.Run] first checks the repository's own configuration with
//     [Git.CheckConfig] and refuses to start git when it names a program
//     ([ErrUnsafeConfig]). That list is a denylist of known keys: it is
//     defense in depth, and the forced options and the environment are the
//     protection that does not depend on it.
//
// A git that outlives its context gets SIGTERM, so it can remove its lock
// files, and is killed after the kill delay ([WithKillDelay]). Git runs in
// its own process group and the whole group is signaled, so its children
// (ssh, filters, remote helpers) do not outlive the call.
// [Git.ClearStaleIndexLock] removes the index.lock of one that was killed
// anyway.
//
// # Entry points
//
//   - [New] with [WithIdentity], [WithKillDelay], [WithGuardTimeout],
//     [WithEnv], [WithHome], [WithClock], [WithRedactor] and
//     [WithRefuseGitlinks] builds a [*Git]; call [Git.Close] when done.
//   - [Git.Run] and [Git.RunInput] run a subcommand; failures are an [*Error].
//   - [Git.RevParse], [Git.IsAncestor], [Git.Count], [Git.Bundle] and
//     [Git.Unbundle] cover history queries and offline transfer.
//   - [Git.WorktreeAdd] and [Git.WorktreeRemove] manage linked worktrees;
//     removal refuses anything that would lose work ([*RefusalError]).
//   - [ValidBranch], [ValidRelPath], [ParseRemote], [RedactURL] and [IsSSH]
//     check names and addresses before they reach a command line.
//
// # Limits
//
// The checks run before git starts. A process that keeps writing the
// repository while git runs can change files after they were checked; run git
// only while no untrusted process works in the repository when that matters.
// gitexec does not check that .git is a plain directory of the checkout (a
// symlink or gitdir file can point git at another repository); resolve that
// before handing a folder over.
//
// # Zero values and concurrency
//
// The zero [Git] is not usable; create one with [New]. A Git is safe for
// concurrent use; concurrent git calls in one repository still contend for
// its lock files like any other git. The helpers [ValidBranch],
// [ValidRelPath], [ParseRemote], [RedactURL] and [IsSSH] are pure functions.
package gitexec
