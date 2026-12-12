package core_test

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
)

func TestConfigMarshalText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		c    core.Config
		want string
	}{
		{"empty", core.Config{}, ""},
		{
			"everything",
			core.Config{
				Shell: []string{"/bin/sh", "-l"}, DetachKey: `ctrl+\`, WaitTimeout: 90 * time.Second,
				Notes: new(false), NotesQuiet: new(1500 * time.Millisecond), DraftWait: new(time.Duration(0)),
				Headless: &core.Size{Cols: 120, Rows: 40}, HistoryMB: new(2.5), RestoreScreen: new(true),
				Socket: "/run/\"hc\"\n.sock", MachineTimeout: time.Minute, CloudURL: "https://cloud.example",
			},
			"shell = [\"/bin/sh\", \"-l\"]\ndetach_key = \"ctrl+\\\\\"\nwait_timeout = 90.0\nnotes = false\n" +
				"notes_quiet = 1.5\ndraft_wait = 0.0\nheadless = \"120x40\"\nhistory_mb = 2.5\nrestore_screen = true\n" +
				"socket = \"/run/\\\"hc\\\"\\n.sock\"\nmachine_timeout = 60.0\ncloud_url = \"https://cloud.example\"\n",
		},
		{"control characters", core.Config{DetachKey: "a\x01\t\r"}, "detach_key = \"a\\u0001\\t\\r\"\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := tt.c.MarshalText()
			if err != nil || string(got) != tt.want {
				t.Fatalf("got %q, %v\nwant %q", got, err, tt.want)
			}
		})
	}
}

func TestConfigInvalid(t *testing.T) {
	t.Parallel()
	bad := []core.Config{
		{Shell: []string{}},
		{Shell: []string{""}},
		{Shell: []string{"\xff"}},
		{WaitTimeout: -time.Second},
		{DraftWait: new(-time.Second)},
		{Headless: &core.Size{Cols: 0, Rows: 10}},
		{HistoryMB: new(-1.0)},
		{HistoryMB: new(math.Inf(1))},
		{Socket: "\xff"},
	}
	for _, c := range bad {
		if _, err := c.MarshalText(); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v: %v", c, err)
		}
	}
}
