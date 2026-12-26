package sqlbackup

import (
	"path/filepath"
	"testing"
)

// The cleanup relies on the names os.MkdirTemp makes.
func TestStagingName(t *testing.T) {
	t.Parallel()
	var m Manager
	for _, prefix := range []string{partialPrefix, stagingPrefix} {
		dir, done, err := m.newStaging(t.Context(), t.TempDir(), prefix)
		if err != nil {
			t.Fatal(err)
		}
		if !isStagingName(filepath.Base(dir), prefix) {
			t.Errorf("%q is not recognized", dir)
		}
		done()
	}
}
