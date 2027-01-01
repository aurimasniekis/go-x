package revisions

import "strconv"

// The HTTP protocol between [Handler] and [Client]. Both take the document
// name from the "name" query parameter.
const (
	// headerUnchanged echoes, on a 204 answer, the sequence and digest that
	// are still active, so that no other server's 204 confirms a document.
	headerUnchanged = "Revisions-Unchanged"
	// headerReported marks the 204 answer to a report that was stored.
	headerReported = "Revisions-Reported"

	codeNotActive = "not_active"

	maxQuerySize  = 1024
	maxReportSize = 8 << 10
)

type snapshotBody struct {
	Name        string `json:"name"`
	Number      int64  `json:"number"`
	Digest      string `json:"digest"`
	Sequence    uint64 `json:"sequence"`
	ActivatedAt int64  `json:"activated_at"`
	CreatedAt   int64  `json:"created_at"`
	Content     []byte `json:"content"`
}

type reportBody struct {
	ID       string `json:"id,omitempty"`
	Sequence uint64 `json:"sequence"`
	Digest   string `json:"digest"`
	Pending  int    `json:"pending"`
	MaxAgeMS int64  `json:"max_age_ms"`
	Error    string `json:"error,omitempty"`
}

type errorBody struct {
	Error string `json:"error"`
}

func unchangedValue(sequence uint64, digest string) string {
	return strconv.FormatUint(sequence, 10) + " " + digest
}
