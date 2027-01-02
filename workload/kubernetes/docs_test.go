package kubernetes_test

import (
	"os"
	"strings"
	"testing"
)

// The README lists the rights of the host namespace as the guide does, which
// the integration suite applies.
func TestReadmeListsTheHostRights(t *testing.T) {
	t.Parallel()
	read := func(name string) string {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	_, block, found := strings.Cut(read("docs/rbac.md"), "cannot be the workload namespace:\n\n")
	block, _, _ = strings.Cut(block, "\n## ")
	if !found || !strings.Contains(read("README.md"), strings.TrimSpace(block)) {
		t.Error("README.md does not have the block of docs/rbac.md for the host namespace")
	}
}
