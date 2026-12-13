//go:build !unix

package interactive

import (
	"fmt"

	"github.com/aurimasniekis/go-x/herdr/core"
)

// LaunchShim is the child side of [ShimSelf]. It is not supported on this
// platform and returns an error wrapping [core.ErrUnsupported].
func LaunchShim(secretsFile string, argv []string) error {
	return fmt.Errorf("interactive: LaunchShim: %w", core.ErrUnsupported)
}
