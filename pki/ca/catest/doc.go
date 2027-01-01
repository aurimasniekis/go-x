// Package catest helps to test code that uses package ca.
//
// [Run] is the conformance suite of a ca.Store. [NewSigner] is a CA with a
// root that belongs to somebody else, as a ca.Signer that signs in memory and
// can be told to misbehave. [NewSealer] is a ca.Sealer with a throwaway key.
//
// Nothing here is meant for production: keys are made on the spot and kept in
// memory. [Signer] and [Sealer] are safe for concurrent use.
package catest
