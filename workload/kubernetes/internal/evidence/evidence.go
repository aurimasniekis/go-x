// Package evidence marks the network plugins that the integration suite of the
// module covers. Only packages of the module can name Token, so only they can
// be marked.
package evidence

// Token is the argument of the marker method Proven.
type Token struct{}
