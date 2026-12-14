package dist_test

import (
	"context"
	"fmt"
	"os"

	"github.com/aurimasniekis/go-x/claude/dist"
	"github.com/aurimasniekis/go-x/claude/dist/disttest"
)

// host starts a fake release host with two releases and opens a manager on a temporary cache. The returned function
// cleans everything up. Real code passes dist.WithBaseURL nothing and uses the public host.
func host() (*dist.Manager, func()) {
	srv := disttest.Start()
	srv.Add("2.1.1", disttest.StubBinary("2.1.1"))
	srv.Add("2.1.2", disttest.StubBinary("2.1.2"))
	srv.SetPointer("latest", "2.1.2")
	srv.SetPointer("stable", "2.1.1")
	dir, err := os.MkdirTemp("", "dist-example-")
	if err != nil {
		panic(err)
	}
	m, err := srv.NewManager(dir)
	if err != nil {
		panic(err)
	}
	return m, func() {
		m.Close()
		disttest.MakeWritable(dir)
		_ = os.RemoveAll(dir)
		srv.Close()
	}
}

// Open a cache, resolve a channel to an exact version and install it. Ensure downloads the binary, checks its size
// and SHA-256 against the release manifest and returns the path of the read-only copy.
func ExampleNew() {
	m, done := host()
	defer done()

	ctx := context.Background()
	v, err := m.Resolve(ctx, dist.ChannelStable)
	if err != nil {
		fmt.Println(err)
		return
	}
	inst, err := m.Ensure(ctx, v)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(inst.Version, inst.Size > 0, len(inst.SHA256))
	// Output: 2.1.1 true 64
}

// Resolve maps a channel to the version its pointer names; an exact version is only validated.
func ExampleManager_Resolve() {
	m, done := host()
	defer done()

	for _, target := range []string{"latest", "stable", "2.1.9"} {
		v, err := m.Resolve(context.Background(), target)
		fmt.Println(target, "->", v, err)
	}
	// Output:
	// latest -> 2.1.2 <nil>
	// stable -> 2.1.1 <nil>
	// 2.1.9 -> 2.1.9 <nil>
}

// Acquire resolves what to run for a launch and holds it, so GC cannot remove the binary before the launch is
// recorded. Call release once the run is recorded where GC's inUse callback can see it.
func ExampleManager_Acquire() {
	m, done := host()
	defer done()

	res, release, err := m.Acquire(context.Background(), dist.Request{Target: dist.ChannelLatest})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer release()
	fmt.Println(res.Version, res.Pending(), m.Held())
	// Output: 2.1.2 false [2.1.2]
}

// GC removes versions beyond the newest few, except pinned, in-use and held ones and the channels' targets.
func ExampleManager_GC() {
	srv := disttest.Start()
	defer srv.Close()
	dir, _ := os.MkdirTemp("", "dist-example-")
	defer func() { _ = os.RemoveAll(dir) }()
	defer disttest.MakeWritable(dir)
	m, err := srv.NewManager(dir, dist.WithKeep(1))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer m.Close()

	ctx := context.Background()
	for _, v := range []string{"2.1.1", "2.1.2", "2.1.3"} {
		srv.Add(v, disttest.StubBinary(v))
		if _, err := m.Ensure(ctx, dist.Version(v)); err != nil {
			fmt.Println(err)
			return
		}
	}
	removed, err := m.GC(ctx, []dist.Version{"2.1.1"}, nil) // 2.1.1 is pinned by a profile
	fmt.Println(removed, err)
	// Output: [2.1.2] <nil>
}

func ExampleCompareVersions() {
	fmt.Println(dist.CompareVersions("2.1.10", "2.1.9"), dist.CompareVersions("2.0.0", "2.0.0"), dist.ValidVersion("v2.0.0"))
	// Output: 1 0 false
}
