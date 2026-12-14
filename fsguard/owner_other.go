//go:build !unix

package fsguard

import "os"

func foreignOwner(os.FileInfo) (int, bool) { return 0, false }
