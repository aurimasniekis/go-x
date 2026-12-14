// Package storetest is a conformance suite for [objstore.Store]
// implementations.
//
// [Run] puts a store through the behavior every backend must share: puts that
// verify their SHA-256 and size and leave nothing behind on failure, seekable
// objects, missing keys, replacement, deletion, key validation and
// cancellation. When the store also implements [objstore.Lister] or
// [objstore.Renamer], those are exercised as well.
//
// Call it from a test with a constructor that returns a fresh, empty store for
// each call. The suite runs its cases in parallel, one store each, so the
// constructor must be safe to call concurrently and the stores must not share
// objects.
package storetest
