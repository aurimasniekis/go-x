// Package redact keeps secrets out of logs and error messages.
//
// It offers three complementary tools:
//
//   - [Secret] wraps a sensitive value so that slog, the fmt package,
//     encoding/json and text encoders all print [Redacted] instead of it.
//     Only [Secret.Reveal] returns the value.
//   - [Redactor.ReplaceAttr] plugs into [slog.HandlerOptions]: it hides the
//     value of every attribute whose key or group names a secret
//     ("password", "clientSecret", "X-Api-Key", "access_token", ...) and
//     masks credentials found inside messages, strings and errors.
//   - [Redactor.Text] masks credentials in free text: registered secrets
//     ([Redactor.Add]), value patterns such as "Bearer ...", URL passwords,
//     "access_token=..." query parameters, JSON fields, JSON Web Tokens and
//     PEM private keys ([DefaultPatterns]), and API keys recognized by their
//     prefix, such as "ghp_..." or "sk-..." ([DefaultTokenPrefixes]).
//
// [New] builds a Redactor from the built-in rules plus options:
// [WithKeys], [WithKeySuffixes] and [WithExactKeys] add sensitive keys,
// [WithAllowedKeys] exempts keys, [WithPatterns] and [WithTokenPrefixes]
// add value rules, and [WithoutDefaults] drops the built-in ones.
//
// Redaction is a safety net, not a guarantee: rules recognize common
// shapes of secrets, and a secret in an unexpected shape passes through.
// Keep secrets in [Secret] values, register the ones the program knows
// with [Redactor.Add], and add rules for your own formats.
//
// # Zero values and concurrency
//
// The zero [Redactor] is ready to use and has the default rules. A
// Redactor is safe for concurrent use, including [Redactor.Add] while other
// goroutines log; it must not be copied after first use. The zero [Secret]
// holds the zero value of its type.
package redact
