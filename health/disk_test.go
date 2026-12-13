package health_test

import (
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/aurimasniekis/go-x/health"
)

func diskSupported() bool { return runtime.GOOS == "linux" || runtime.GOOS == "darwin" }

func TestStatDisk(t *testing.T) {
	t.Parallel()
	u, err := health.StatDisk(t.TempDir())
	if !diskSupported() {
		if !errors.Is(err, health.ErrUnsupported) {
			t.Fatalf("StatDisk = %v, want ErrUnsupported", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if u.Total == 0 || u.Avail > u.Total || u.Free > u.Total || u.Avail > u.Free {
		t.Errorf("implausible usage %+v", u)
	}
	if p := u.UsedPercent(); p < 0 || p > 100 {
		t.Errorf("used = %v%%", p)
	}
	_, err = health.StatDisk(filepath.Join(t.TempDir(), "missing"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing path: %v", err)
	}
	if pe, ok := errors.AsType[*os.PathError](err); !ok || pe.Op != "statfs" {
		t.Errorf("missing path error = %#v", err)
	}
}

func TestDiskUsage(t *testing.T) {
	t.Parallel()
	const gib = 1 << 30
	u := health.DiskUsage{Total: 100 * gib, Free: 4 * gib, Avail: 3 * gib}
	tests := []struct {
		name    string
		u       health.DiskUsage
		bytes   uint64
		pct     float64
		reserve uint64
		below   bool
	}{
		{"none", u, 0, 0, 0, false},
		{"bytes only", u, 2 * gib, 0, 2 * gib, false},
		{"percent wins", u, 2 * gib, 5, 5 * gib, true},
		{"bytes win", u, 6 * gib, 5, 6 * gib, true},
		{"fraction of a percent", u, 0, 0.5, gib / 2, false},
		{"negative percent", u, 0, -5, 0, false},
		{"NaN percent", u, 0, math.NaN(), 0, false},
		{"over 100 percent", u, 0, 250, 100 * gib, true},
		{"infinite percent", u, 0, math.Inf(1), 100 * gib, true},
		{"exactly at reserve", u, 3 * gib, 0, 3 * gib, false},
		{"empty filesystem", health.DiskUsage{}, 0, 50, 0, false},
		{"huge total", health.DiskUsage{Total: math.MaxUint64, Avail: math.MaxUint64}, 0, 100, math.MaxUint64, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if r := tt.u.Reserve(tt.bytes, tt.pct); r != tt.reserve {
				t.Errorf("Reserve = %d, want %d", r, tt.reserve)
			}
			if b := tt.u.BelowReserve(tt.bytes, tt.pct); b != tt.below {
				t.Errorf("BelowReserve = %v, want %v", b, tt.below)
			}
		})
	}
}

func TestUsedPercent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		u    health.DiskUsage
		want float64
	}{
		{health.DiskUsage{}, 0},
		{health.DiskUsage{Total: 100, Avail: 20}, 80},
		{health.DiskUsage{Total: 100, Avail: 100}, 0},
		{health.DiskUsage{Total: 10, Avail: 20}, 0},
	}
	for _, tt := range tests {
		if got := tt.u.UsedPercent(); got != tt.want {
			t.Errorf("%+v: UsedPercent = %v, want %v", tt.u, got, tt.want)
		}
	}
}

func TestDiskSpaceCheck(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tests := []struct {
		name     string
		path     string
		bytes    uint64
		wantCode string
		wantErr  error
	}{
		{"no reserve", dir, 0, "", nil},
		{"huge reserve", dir, math.MaxUint64, health.CodeDiskLow, health.ErrBelowReserve},
		{"missing path", filepath.Join(dir, "missing"), 0, health.CodeDiskStat, fs.ErrNotExist},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			chk := health.DiskSpace("disk.data", tt.path, tt.bytes, 0)
			if chk.Name != "disk.data" || chk.Required {
				t.Errorf("check = %+v, want optional disk.data", chk)
			}
			err := chk.Func(t.Context())
			if !diskSupported() {
				if err != nil {
					t.Errorf("err = %v, want the check skipped (nil) on an unsupported platform", err)
				}
				return
			}
			he, _ := errors.AsType[*health.Error](err)
			if tt.wantCode == "" {
				if err != nil {
					t.Errorf("err = %v", err)
				}
				return
			}
			if he == nil || he.Code != tt.wantCode || !he.Degraded || !errors.Is(err, tt.wantErr) {
				t.Errorf("err = %v, want code %s wrapping %v", err, tt.wantCode, tt.wantErr)
			}
		})
	}
}

func TestDirWritable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	chk := health.DirWritable("data", dir)
	if !chk.Required || chk.Name != "data" {
		t.Errorf("check = %+v, want required data", chk)
	}
	if err := chk.Func(t.Context()); err != nil {
		t.Fatalf("writable dir: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Errorf("probe file left behind: %v %v", entries, err)
	}
	err = health.DirWritable("data", filepath.Join(dir, "missing")).Func(t.Context())
	if he, _ := errors.AsType[*health.Error](err); he == nil || he.Code != health.CodeNotWritable || he.Degraded {
		t.Errorf("missing dir: %v", err)
	}
}

func TestDirWritableReadOnly(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs Unix permissions and a non-root user")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // a directory needs x to be listed; the test drops w only
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // restores the TempDir default so cleanup can remove it
	err := health.DirWritable("data", dir).Func(t.Context())
	if he, _ := errors.AsType[*health.Error](err); he == nil || he.Code != health.CodeNotWritable || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("read-only dir: %v", err)
	}
}
