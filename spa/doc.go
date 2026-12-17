// Package spa serves a built single-page web application, usually embedded
// in the binary with go:embed, with the rules such a UI needs:
//
//   - an existing file is served as is, with a Content-Type from its
//     extension (a .webmanifest file is always application/manifest+json);
//   - a path that names no file and has no extension is a client-side
//     route, so it gets the shell (index.html) with 200, and deep links and
//     reloads reach the router;
//   - a missing file with an extension, or anything missing under an
//     immutable prefix, is a 404, never the shell;
//   - paths under an API prefix ([WithAPIPrefix]) are always a 404, so the UI
//     never answers for the API;
//   - files named by [WithHidden] are a 404 too, and [WithShell] picks a shell
//     other than index.html;
//   - dot files and directories (.env, .gitkeep, .well-known) are never
//     served;
//   - only GET and HEAD are allowed;
//   - when the tree has no index.html (the frontend was not built), routes get
//     a 503 or the [WithNotBuilt] handler.
//
// Cache rules: files under the immutable prefixes (assets/ by default) are
// content-hashed by the bundler and cached for a year as immutable; the shell
// and the files named by [WithRevalidate] (a service worker, a web app
// manifest) are revalidated on every use; any other file is cached for an
// hour. [WithETag] adds strong SHA-256 ETags, so revalidation is a 304.
//
// [WithNonce] adds a per-request CSP nonce to every script, style and link
// tag of the shell, and optionally a meta tag that carries it to code that
// creates style elements at run time. [WithCSP] sends a Content-Security-Policy
// with the shell, with [NoncePlaceholder] replaced by that nonce.
//
// The main entry point is [New], which reads the whole tree once and returns a
// [Handler]. [Sub] narrows an embedded tree to its build directory. A Handler
// is immutable after New and safe for concurrent use; the zero Handler serves
// an empty, not built UI.
package spa
