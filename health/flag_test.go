package health_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/health"
)

func TestFlag(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		ok       func() bool
		wantCode string
	}{
		{"set", func() bool { return true }, ""},
		{"unset", func() bool { return false }, "not_ready"},
		{"nil func", nil, "not_ready"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			chk := health.Flag("flag", "not_ready", tt.ok)
			if chk.Name != "flag" || chk.Required {
				t.Errorf("check = %+v, want optional flag", chk)
			}
			err := chk.Func(t.Context())
			if tt.wantCode == "" {
				if err != nil {
					t.Errorf("err = %v", err)
				}
				return
			}
			he, _ := errors.AsType[*health.Error](err)
			if he == nil || he.Code != tt.wantCode || he.Degraded || he.Err != nil {
				t.Errorf("err = %#v, want code %s", err, tt.wantCode)
			}
		})
	}
}

func TestFlagInChecker(t *testing.T) {
	t.Parallel()
	on := false
	c := health.New(health.WithCacheTTL(0))
	c.MustAdd(health.Flag("warm", "cold", func() bool { return on }))
	c.MarkReady()
	if r := c.Evaluate(t.Context()); r.Checks[0].Code != "cold" || r.Checks[0].Status != health.CheckDegraded {
		t.Errorf("unset: %+v", r.Checks[0])
	}
	on = true
	if r := c.Evaluate(t.Context()); r.Checks[0].Status != health.CheckOK {
		t.Errorf("set: %+v", r.Checks[0])
	}
}

func TestBuiltinCustomCodes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	t.Run("disk low", func(t *testing.T) {
		t.Parallel()
		if !diskSupported() {
			t.Skip("no filesystem statistics")
		}
		chk := health.DiskSpace("d", dir, ^uint64(0), 0, health.WithCode(health.CodeDiskLow, "disk_reserve"))
		he, _ := errors.AsType[*health.Error](chk.Func(t.Context()))
		if he == nil || he.Code != "disk_reserve" || !errors.Is(he, health.ErrBelowReserve) {
			t.Errorf("err = %#v", he)
		}
	})
	t.Run("disk stat", func(t *testing.T) {
		t.Parallel()
		if !diskSupported() {
			t.Skip("no filesystem statistics")
		}
		chk := health.DiskSpace("d", missing, 0, 0, health.WithCode(health.CodeDiskStat, "disk_unknown"))
		if he, _ := errors.AsType[*health.Error](chk.Func(t.Context())); he == nil || he.Code != "disk_unknown" {
			t.Errorf("err = %#v", he)
		}
	})
	t.Run("not writable", func(t *testing.T) {
		t.Parallel()
		chk := health.DirWritable("w", missing, health.WithCode(health.CodeNotWritable, "data_ro"))
		if he, _ := errors.AsType[*health.Error](chk.Func(t.Context())); he == nil || he.Code != "data_ro" {
			t.Errorf("err = %#v", he)
		}
	})
	t.Run("invalid code keeps default", func(t *testing.T) {
		t.Parallel()
		chk := health.DirWritable("w", missing, health.WithCode(health.CodeNotWritable, "NOT VALID"))
		if he, _ := errors.AsType[*health.Error](chk.Func(t.Context())); he == nil || he.Code != health.CodeNotWritable {
			t.Errorf("err = %#v", he)
		}
	})
}
