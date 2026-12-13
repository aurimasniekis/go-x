//go:build !linux && !darwin

package health

func statDisk(string) (DiskUsage, error) { return DiskUsage{}, ErrUnsupported }
