// Package memorytest is a conformance suite for llm/memory backends:
// [memory.Blobs] (and [memory.BlobLister] when implemented) and
// [memory.Heads].
//
// [Run] checks content storage and isolation between scopes, the head's
// compare-and-swap under a goroutine race, and, through a [memory.Store] on
// the backend, many sessions committing at once (every change lands, nothing
// is lost to conflicts) and history maintenance. Run it with -race.
//
// Call it with a constructor that returns a fresh, empty backend for each
// call; cases run in parallel, one backend each.
package memorytest
