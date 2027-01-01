package bootstrap_test

import "context"

// contextForBuild outlives the test that builds first: others use the result.
func contextForBuild() context.Context { return context.Background() }
