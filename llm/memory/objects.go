package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

// formatVersion is the version of the stored object formats.
const formatVersion = 1

// File is one file of a snapshot.
type File struct {
	// Path is the file's path in the collection.
	Path string `json:"path"`
	// Blob is the hex SHA-256 of the content.
	Blob string `json:"blob"`
	// Size is the content length in bytes.
	Size int64 `json:"size"`
}

// Snapshot is the complete file list of one revision, sorted by path.
type Snapshot struct {
	// Revision is the revision the snapshot belongs to ("" for an empty
	// collection).
	Revision string
	// Files are the files, sorted by path.
	Files []File
}

type snapshotObject struct {
	T     string `json:"t"`
	V     int    `json:"v"`
	Files []File `json:"files"`
}

// ChangeRecord is one file a revision changed relative to its parent.
type ChangeRecord struct {
	// Op is "put" or "delete".
	Op string `json:"op"`
	// Path is the file.
	Path string `json:"path"`
}

// MergeEvent records one decision made while applying a commit. Revisions
// written before commits stopped merging also hold the kinds listed under
// "Legacy merge event kinds".
type MergeEvent struct {
	// Path is the file the decision is about.
	Path string `json:"path"`
	// Kind is one of the MergeX constants.
	Kind string `json:"kind"`
	// Key is the frontmatter key, for [MergeFrontmatter].
	Key string `json:"key,omitempty"`
	// Old is the value that lost, for [MergeFrontmatter].
	Old string `json:"old,omitempty"`
	// Sibling is the conflict sibling's path, for [MergeSibling].
	Sibling string `json:"sibling,omitempty"`
}

// Merge event kinds.
const (
	// MergeIgnored means the change was dropped, such as an edit of the
	// generated index file.
	MergeIgnored = "ignored"
)

// Legacy merge event kinds: only revisions written by earlier versions,
// which merged concurrent edits, hold them.
const (
	// MergeClean meant both sides edited the file and the line merge was
	// clean.
	MergeClean = "merged"
	// MergeSibling meant the edits overlapped and the commit's version was
	// written as a conflict sibling.
	MergeSibling = "sibling"
	// MergeEditBeatsDelete meant the commit edited a file the head had
	// deleted and the edit was kept.
	MergeEditBeatsDelete = "edit-beats-delete"
	// MergeKeptEdit meant the commit deleted a file the head had edited
	// and the edit was kept.
	MergeKeptEdit = "kept-edit"
	// MergeFrontmatter meant both sides changed one frontmatter scalar
	// differently and the commit's value won.
	MergeFrontmatter = "frontmatter"
)

// MergeRecord is stored with a commit that was applied on top of a head that
// had moved past its base (the commit touched no file that moved).
type MergeRecord struct {
	// Onto is the head revision the commit was applied onto.
	Onto string `json:"onto"`
	// Events are the decisions worth recording.
	Events []MergeEvent `json:"events,omitempty"`
}

// Revision is one entry of a collection's linear history.
type Revision struct {
	// Hash is the revision's hex SHA-256 (not stored in the object).
	Hash string `json:"-"`
	// Parent is the previous revision, "" for the first (or oldest kept).
	Parent string `json:"parent,omitempty"`
	// Snapshot is the hex SHA-256 of the revision's snapshot object.
	Snapshot string `json:"snapshot"`
	// Base is the revision the commit's author started from.
	Base string `json:"base,omitempty"`
	// Key is the commit's idempotency key.
	Key string `json:"key,omitempty"`
	// Session, Author and Reason are copied from the commit's [Meta].
	Session string `json:"session,omitempty"`
	Author  string `json:"author,omitempty"`
	Reason  string `json:"reason,omitempty"`
	// At is when the revision was made, in UTC.
	At time.Time `json:"at"`
	// Changes are the files that differ from the parent.
	Changes []ChangeRecord `json:"changes,omitempty"`
	// Merge is set when the commit was merged onto a moved head.
	Merge *MergeRecord `json:"merge,omitempty"`
}

type revisionObject struct {
	T string `json:"t"`
	V int    `json:"v"`
	Revision
}

type sum = [32]byte

func hashOf(data []byte) sum { return sha256.Sum256(data) }

func hexOf(s sum) string { return hex.EncodeToString(s[:]) }

func parseHash(h string) (sum, error) {
	var s sum
	if len(h) != 64 {
		return s, fmt.Errorf("%w: hash %q", ErrCorrupt, h)
	}
	if _, err := hex.Decode(s[:], []byte(h)); err != nil {
		return s, fmt.Errorf("%w: hash %q", ErrCorrupt, h)
	}
	return s, nil
}

func encodeSnapshot(files []File) []byte {
	if files == nil {
		files = []File{}
	}
	b, _ := json.Marshal(snapshotObject{T: "snapshot", V: formatVersion, Files: files}) //nolint:errchkjson // plain struct
	return b
}

func encodeRevision(r *Revision) []byte {
	b, _ := json.Marshal(revisionObject{T: "revision", V: formatVersion, Revision: *r}) //nolint:errchkjson // plain struct
	return b
}

func decodeSnapshot(data []byte) ([]File, error) {
	var o snapshotObject
	if err := json.Unmarshal(data, &o); err != nil || o.T != "snapshot" || o.V != formatVersion {
		return nil, fmt.Errorf("%w: not a snapshot", ErrCorrupt)
	}
	return o.Files, nil
}

func decodeRevision(h string, data []byte) (*Revision, error) {
	var o revisionObject
	if err := json.Unmarshal(data, &o); err != nil || o.T != "revision" || o.V != formatVersion {
		return nil, fmt.Errorf("%w: revision %s", ErrCorrupt, h)
	}
	r := o.Revision
	r.Hash = h
	return &r, nil
}
