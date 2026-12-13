//go:build !plan9

package health

import (
	"errors"
	"syscall"
	"testing"
)

func TestWriteErrorCustomCodes(t *testing.T) {
	t.Parallel()
	cc := newCheckConfig([]CheckOption{
		WithCode(CodeDiskFull, "vol_full"),
		WithCode(CodeNotWritable, "Bad Code"),
		nil,
	})
	tests := []struct {
		err  error
		code string
	}{
		{syscall.ENOSPC, "vol_full"},
		{syscall.EACCES, CodeNotWritable},
	}
	for _, tt := range tests {
		if he, ok := errors.AsType[*Error](cc.writeError(tt.err)); !ok || he.Code != tt.code {
			t.Errorf("writeError(%v) = %#v, want code %s", tt.err, he, tt.code)
		}
	}
}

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
		he, ok := errors.AsType[*Error](checkConfig{}.writeError(tt.err))
		if !ok || he.Code != tt.code || he.Degraded != tt.degraded || !errors.Is(he, tt.err) {
			t.Errorf("writeError(%v) = %#v", tt.err, he)
		}
	}
}
