package recording

import "encoding/json"

// decodeLine decodes one JSON line of a segment.
func decodeLine(line []byte) (Record, bool) {
	var r Record
	if err := json.Unmarshal(line, &r); err != nil {
		return Record{}, false
	}
	return r, true
}

// appendLine appends r as one JSON line to b.
func appendLine(b []byte, r Record) ([]byte, error) {
	line, err := json.Marshal(r)
	if err != nil {
		return b, err //nolint:wrapcheck // callers wrap
	}
	b = append(b, line...)
	return append(b, '\n'), nil
}
