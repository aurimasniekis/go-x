package disttest_test

import (
	"context"
	"fmt"
	"os"

	"github.com/aurimasniekis/go-x/claude/dist/disttest"
)

// Publish a release on the fake host, point a channel at it and install it into a cache directory. In a test, use
// disttest.New(t) and srv.Manager(t, t.TempDir()), which clean up for you.
func Example() {
	srv := disttest.Start()
	defer srv.Close()
	srv.Add("2.1.100", disttest.StubBinary("2.1.100"))
	srv.SetPointer("stable", "2.1.100")

	dir, _ := os.MkdirTemp("", "dist-example-")
	defer func() { _ = os.RemoveAll(dir) }()
	defer disttest.MakeWritable(dir) // verified version directories are read-only

	m, err := srv.NewManager(dir)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer m.Close()

	ctx := context.Background()
	v, _ := m.Resolve(ctx, "stable")
	inst, err := m.Ensure(ctx, v)
	fmt.Println(inst.Version, err)
	// Output: 2.1.100 <nil>
}
