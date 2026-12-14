// Package objstore is a small blob store: a [Store] interface with local-disk
// ([Local]) and S3 ([S3]) backends, checksum-verified puts, seekable objects,
// copy and migrate between backends, and content-addressed storage with
// deduplication and garbage collection ([CAS]).
//
// A [Store] has four methods: Put, Open, Stat and Delete, over slash-separated
// keys. Put takes the content's size and SHA-256 and refuses a mismatch with
// [ErrChecksum], leaving nothing behind; Open returns an [Object], a
// [io.ReadSeekCloser] with its [Info], so HTTP range requests and
// [net/http.ServeContent] work over either backend. Missing keys return
// [ErrNotFound], which also matches [io/fs.ErrNotExist].
//
// Listing and renaming are optional interfaces, [Lister] and [Renamer], found
// by type assertion: [Local] implements both, [S3] implements [Lister] only.
// [Migrate] needs a [Lister] source. [Verified] wraps any store so that
// content-addressed keys are checked on put and on read.
//
// [Copy] and [Migrate] move objects between any two stores, spooling to a
// temporary file where the key does not already name the content's SHA-256.
// [CAS] stores content under its SHA-256 on any [Store]: writing the same
// bytes again stores nothing, reads are verified, and [CAS.GC] removes blobs
// that are old and that the caller no longer references.
//
// Package [github.com/aurimasniekis/go-x/objstore/storetest] is a conformance
// suite for [Store] implementations; this module runs it against [Local] and
// [S3] (over the s3test fake).
//
// All types are safe for concurrent use. The zero value of [CAS] works once
// its Store is set; [Local] and [S3] have no zero value, build them with
// [NewLocal] and [NewS3]. Errors are wrapped with the key and tested with
// [errors.Is] against [ErrNotFound], [ErrChecksum], [ErrSize],
// [ErrInvalidKey], [ErrInvalidOption] and [ErrTooLarge].
package objstore
