package sqlusers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every write of accounts and groups goes through Store.write, which records
// it. A transaction opened elsewhere would get around WithRecord.
func TestOneWritePath(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(src), "db.Tx("); n > 0 {
			got[f] = n
		}
	}
	// schema.go creates the tables.
	if len(got) != 2 || got["store.go"] != 1 || got["schema.go"] != 1 {
		t.Errorf("write transactions by file = %v", got)
	}
}
