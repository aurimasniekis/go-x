// Package remote serves llm/memory sessions over HTTP: [NewHandler] exposes a
// [memory.Repository] (usually a [*memory.Store]) as a small JSON API, and
// [Client] implements memory.Repository against it, so an agent on another
// host or in a container runs an ordinary [memory.Session] with
// memory.OpenSession(ctx, client, spec).
//
// The API has two endpoints, both POST with JSON bodies:
//
//   - /checkout {"scope","rev","have"} returns a [memory.Tree]: the files of
//     a revision, without the content of blobs listed in have;
//   - /commit {"scope","base","changes","meta"} returns a [memory.Result].
//
// Every request goes through an [Authorizer], which is asked for the
// [Access] the request needs (a commit that may change policy files needs
// [AccessPolicy] too); there is no anonymous mode. [WithMeta] lets the
// server stamp commit metadata, such as the author, from the authenticated
// caller instead of trusting the client. Errors are RFC 9457 problem
// documents (package apperr) whose code the Client maps back to the memory
// sentinel errors, so errors.Is works across the wire. Request bodies are
// capped ([WithMaxBodyBytes]); wrap the handler in a timeout and a
// concurrency limit. The Client never follows redirects and checks checkout
// content against its hashes.
//
// Handler and Client are safe for concurrent use.
package remote
