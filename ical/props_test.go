package ical_test

import (
	"strings"
	"testing"

	goical "github.com/emersion/go-ical"

	"github.com/aurimasniekis/go-x/ical"
)

func TestSetText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, prop, value string
		wantValueParam    bool
	}{
		{"TZOFFSETFROM has no VALUE", goical.PropTimezoneOffsetFrom, "-0500", false},
		{"TZOFFSETTO has no VALUE", goical.PropTimezoneOffsetTo, "+0100", false},
		{"SEQUENCE has no VALUE", goical.PropSequence, "3", false},
		{"lowercase name", "sequence", "3", false},
		{"SUMMARY is text", goical.PropSummary, "a, b; c", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			props := goical.Props{}
			ical.SetText(props, tt.prop, tt.value)
			p := props.Get(tt.prop)
			if p == nil {
				t.Fatal("property not set")
			}
			if tt.prop == goical.PropSummary && p.Value != "a\\, b\\; c" {
				t.Errorf("value = %q, want escaped text", p.Value)
			}
			if got := p.Params.Get(goical.ParamValue) != ""; got != tt.wantValueParam {
				t.Errorf("VALUE param present = %v, want %v (%v)", got, tt.wantValueParam, p.Params)
			}
		})
	}
	// The go-ical behavior this works around.
	props := goical.Props{}
	props.SetText(goical.PropSequence, "3")
	if props.Get(goical.PropSequence).Params.Get(goical.ParamValue) == "" {
		t.Log("go-ical no longer adds VALUE=TEXT to SEQUENCE; SetText can be retired")
	}
	if !strings.EqualFold(goical.PropSequence, "SEQUENCE") {
		t.Fatal("unreachable")
	}
}
