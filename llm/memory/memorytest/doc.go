// Package memorytest is a conformance suite for llm/memory backends:
// [memory.Blobs] (and [memory.BlobLister] when implemented) and
// [memory.Heads].
//
// [Run] checks content storage and isolation between scopes, the head's
// compare-and-swap under a goroutine race, the garbage-collection write
// barrier (Touch against Delete), and, through a [memory.Store] on the
// backend, many sessions committing at once with the default retries (every
// change lands, nothing is lost to conflicts), history maintenance, and a
// commit that brings content back while maintenance collects it. Stores with
// [memory.WithRejectStale] are checked too: sessions retry after
// [memory.ErrConflict] until every change lands, and writers racing from one
// base revision see one winner and the rest rejected. Run it
// with -race. Set [Backend.Other] to exercise cross-process locking.
//
// Call it with a constructor that returns a fresh, empty backend for each
// call; cases run in parallel, one backend each.
package memorytest
