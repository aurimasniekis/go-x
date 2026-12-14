package health

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
)

// Codes set by the built-in checks. Remap one with [WithCode].
const (
	// CodeNotWritable is set by [DirWritable] when the probe file cannot be
	// written.
	CodeNotWritable = "not_writable"
	// CodeDiskFull is set by [DirWritable] when the filesystem is full.
	CodeDiskFull = "disk_full"
	// CodeDiskLow is set by [DiskSpace] when free space is below the
	// reserve.
	CodeDiskLow = "disk_low"
	// CodeDiskStat is set by [DiskSpace] when the filesystem cannot be
	// queried.
	CodeDiskStat = "disk_stat"
)

// ErrUnsupported is returned by [StatDisk] on platforms other than Linux
// and macOS.
var ErrUnsupported = errors.New("health: filesystem statistics not supported on this platform")

// ErrBelowReserve is the detail of a [DiskSpace] failure: free space is
// below the reserve.
var ErrBelowReserve = errors.New("free space below reserve")

// DiskUsage is the capacity of a filesystem, in bytes.
type DiskUsage struct {
	// Total is the size of the filesystem.
	Total uint64
	// Free is the free space, including blocks reserved for the superuser.
	Free uint64
	// Avail is the space available to an unprivileged process.
	Avail uint64
}

// StatDisk returns the capacity of the filesystem holding path. It returns
// an [*os.PathError] when the filesystem cannot be queried (errors.Is
// with [os.ErrNotExist] works for a missing path) and [ErrUnsupported] on
// platforms other than Linux and macOS.
func StatDisk(path string) (DiskUsage, error) { return statDisk(path) }

// UsedPercent returns the used share of the filesystem as an unprivileged
// process sees it, from 0 to 100: (Total-Avail)/Total.
func (u DiskUsage) UsedPercent() float64 {
	if u.Total == 0 || u.Avail >= u.Total {
		return 0
	}
	return float64(u.Total-u.Avail) / float64(u.Total) * 100
}

// Reserve returns the free space to keep: the larger of minFreeBytes and
// minFreePercent of Total, so the reserve is breached when available space
// falls below either. A percent outside 0-100 is clamped; NaN counts as 0.
func (u DiskUsage) Reserve(minFreeBytes uint64, minFreePercent float64) uint64 {
	r := minFreeBytes
	if minFreePercent > 0 {
		pct := math.Min(minFreePercent, 100)
		p := uint64(float64(u.Total) * pct / 100)
		if pct == 100 || p > u.Total {
			p = u.Total
		}
		r = max(r, p)
	}
	return r
}

// BelowReserve reports whether available space is below the reserve.
func (u DiskUsage) BelowReserve(minFreeBytes uint64, minFreePercent float64) bool {
	return u.Avail < u.Reserve(minFreeBytes, minFreePercent)
}

// CheckOption customizes a built-in check such as [DiskSpace] and
// [DirWritable]. Options are applied when the check is built.
type CheckOption func(*checkConfig)

type checkConfig struct{ codes map[string]string }

// WithCode makes a built-in check report code instead of its default
// code def, one of [CodeNotWritable], [CodeDiskFull], [CodeDiskLow] and
// [CodeDiskStat]: WithCode(CodeDiskLow, "disk_reserve"). An invalid code
// (see [Error]) is ignored, so the default stays. Defaults are unchanged
// without it.
func WithCode(def, code string) CheckOption {
	return func(c *checkConfig) {
		if !validCode(code) {
			return
		}
		if c.codes == nil {
			c.codes = map[string]string{}
		}
		c.codes[def] = code
	}
}

func newCheckConfig(opts []CheckOption) checkConfig {
	var c checkConfig
	for _, o := range opts {
		if o != nil {
			o(&c)
		}
	}
	return c
}

func (c checkConfig) code(def string) string {
	if s, ok := c.codes[def]; ok {
		return s
	}
	return def
}

// DiskSpace returns an optional check that degrades readiness when the
// space available on the filesystem holding path is below the reserve
// ([DiskUsage.Reserve]): code [CodeDiskLow], with [ErrBelowReserve] in
// the detail. When the filesystem cannot be queried it degrades with
// [CodeDiskStat]. On platforms where [StatDisk] returns [ErrUnsupported]
// the check cannot know and is skipped: it always passes, so it never
// degrades readiness forever. Set Required on the returned check to fail
// readiness instead. Options such as [WithCode] change the reported codes.
func DiskSpace(name, path string, minFreeBytes uint64, minFreePercent float64, opts ...CheckOption) Check {
	cc := newCheckConfig(opts)
	return Check{Name: name, Func: func(context.Context) error {
		u, err := StatDisk(path)
		if errors.Is(err, ErrUnsupported) {
			return nil
		}
		if err != nil {
			return Degrade(cc.code(CodeDiskStat), err)
		}
		if reserve := u.Reserve(minFreeBytes, minFreePercent); u.Avail < reserve {
			return Degrade(cc.code(CodeDiskLow), fmt.Errorf("%w: %d bytes available, reserve %d bytes",
				ErrBelowReserve, u.Avail, reserve))
		}
		return nil
	}}
}

// DirWritable returns a required check that creates, writes, syncs and
// removes a hidden temporary file in dir. A full filesystem degrades
// readiness with [CodeDiskFull]; any other failure fails it with
// [CodeNotWritable]. Options such as [WithCode] change the reported codes.
func DirWritable(name, dir string, opts ...CheckOption) Check {
	cc := newCheckConfig(opts)
	return Check{Name: name, Required: true, Func: func(context.Context) error {
		f, err := os.CreateTemp(dir, ".health-*")
		if err != nil {
			return cc.writeError(err)
		}
		_, werr := f.WriteString("ok\n")
		serr := f.Sync()
		cerr := f.Close()
		rerr := os.Remove(f.Name())
		if err := errors.Join(werr, serr, cerr, rerr); err != nil {
			return cc.writeError(err)
		}
		return nil
	}}
}

func (c checkConfig) writeError(err error) error {
	if isNoSpace(err) {
		return Degrade(c.code(CodeDiskFull), err)
	}
	return Fail(c.code(CodeNotWritable), err)
}
