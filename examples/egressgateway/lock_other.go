//go:build !linux && !darwin

package main

import "fmt"

// lockFile is not available here, so -docker is refused.
func lockFile(string) (func(), error) {
	return nil, fmt.Errorf("%w: -docker runs on Linux and macOS only", errConfig)
}
