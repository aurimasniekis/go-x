// Package memorytest is a conformance suite for llm/memory backends:
// [memory.Blobs] (and [memory.BlobLister] when implemented) and
// [memory.Heads].
//
// [Run] checks content storage and isolation between scopes, the head's
// compare-and-swap under a goroutine race, the garbage-collection write
// barrier (Touch against Delete), and, through a [memory.Store] on the
// backend, many sessions committing at once with the default retries (a
// session whose note changed meanwhile is rejected with [memory.ErrConflict],
// re-reads and retries, so every change lands), writers racing from one base
// revision (one wins, the others conflict), history maintenance, and a
// commit that brings content back while maintenance collects it. Run it
// with -race. Set [Backend.Other] to exercise cross-process locking.
//
// Call it with a constructor that returns a fresh, empty backend for each
// call; cases run in parallel, one backend each.
package memorytest
