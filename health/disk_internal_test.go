//go:build !plan9

package health

import (
	"errors"
	"syscall"
	"testing"
)

func TestWriteErrorClassifiesFullDisk(t *testing.T) {
	t.Parallel()
	tests := []struct {
		err      error
		code     string
		degraded bool
	}{
		{syscall.ENOSPC, CodeDiskFull, true},
		{errors.Join(errors.New("write"), syscall.ENOSPC), CodeDiskFull, true},
		{syscall.EACCES, CodeNotWritable, false},
	}
	for _, tt := range tests {
		he, ok := errors.AsType[*Error](writeError(tt.err))
		if !ok || he.Code != tt.code || he.Degraded != tt.degraded || !errors.Is(he, tt.err) {
			t.Errorf("writeError(%v) = %#v", tt.err, he)
		}
	}
}
