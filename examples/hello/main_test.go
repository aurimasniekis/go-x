package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/aurimasniekis/go-x/ulid"
)

func TestRun(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	if err := run(t.Context(), &buf); err != nil {
		t.Fatal(err)
	}
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("output is not one JSON object: %v\n%s", err, buf.Bytes())
	}
	if got := line["msg"]; got != "hello from go-x" {
		t.Errorf("msg = %v, want %q", got, "hello from go-x")
	}
	id, ok := line["request_id"].(string)
	if !ok {
		t.Fatalf("request_id missing or not a string: %v", line["request_id"])
	}
	if _, err := ulid.Parse(id); err != nil {
		t.Errorf("request_id %q is not a ULID: %v", id, err)
	}
}
