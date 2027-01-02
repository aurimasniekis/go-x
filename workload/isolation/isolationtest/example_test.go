package isolationtest_test

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
)

// Code that uses a Platform is tested with the fake, which runs no process.
func ExampleNewFake() {
	ctx := context.Background()
	platform := isolationtest.NewFake()

	instance, err := platform.Prepare(ctx, isolation.Launch{
		ID: "job-1", Generation: 1, Image: isolationtest.FakeImage,
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = instance.Close(ctx) }()
	if err := instance.Start(ctx); err != nil {
		fmt.Println(err)
		return
	}

	// The test decides how the workload ends.
	if err := platform.Exit("job-1", 1, 3); err != nil {
		fmt.Println(err)
		return
	}
	code, err := instance.Wait(ctx)
	fmt.Println(code, err)
	// Output: 3 <nil>
}

// Basic is the fake as a platform from before the optional interfaces, for
// code that must do without them.
func ExampleFake_Basic() {
	platform := isolationtest.NewFake().Basic()
	_, ok := platform.(isolation.NoNetworkPlatform)
	fmt.Println(ok)
	// Output: false
}
