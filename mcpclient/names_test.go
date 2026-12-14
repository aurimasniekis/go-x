package mcpclient_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/mcpclient"
)

func TestSplitName(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 65)
	tests := []struct {
		name, slug, tool string
		ok               bool
	}{
		{"files__read", "files", "read", true},
		{"my-srv2__list_all-x", "my-srv2", "list_all-x", true},
		{"a__b__c", "a", "b__c", true},
		{"noseparator", "", "", false},
		{"__tool", "", "", false},
		{"slug__", "", "", false},
		{"Files__read", "", "", false},
		{"1files__read", "", "", false},
		{"files__re ad", "", "", false},
		{"files__" + long, "", "", false},
		{strings.Repeat("a", 32) + "__t", "", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			slug, tool, ok := mcpclient.SplitName(tc.name)
			if slug != tc.slug || tool != tc.tool || ok != tc.ok {
				t.Errorf("SplitName(%q) = %q, %q, %v", tc.name, slug, tool, ok)
			}
		})
	}
}

func TestNamespaceRoundTrip(t *testing.T) {
	t.Parallel()
	if got := mcpclient.Namespace("files", "read"); got != "files__read" {
		t.Fatalf("Namespace = %q", got)
	}
	tests := []struct {
		name string
		tool mcpclient.Tool
		want bool
	}{
		{"ok", mcpclient.Tool{Server: "files", Name: "read"}, true},
		{"bad slug", mcpclient.Tool{Server: "Files", Name: "read"}, false},
		{"bad tool", mcpclient.Tool{Server: "files", Name: "re.ad"}, false},
		{"too long", mcpclient.Tool{Server: "files", Name: strings.Repeat("a", 60)}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.tool.Usable(); got != tc.want {
				t.Errorf("Usable = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestResultText(t *testing.T) {
	t.Parallel()
	var nilResult *mcpclient.Result
	if nilResult.Text() != "" || (&mcpclient.Result{JSON: []byte("{")}).Text() != "" {
		t.Error("Text of nothing must be empty")
	}
	r := &mcpclient.Result{JSON: []byte(`{"content":[{"type":"text","text":"a"},{"type":"image","data":"x"},{"type":"text","text":"b"}]}`)}
	if got := r.Text(); got != "a\nb" {
		t.Errorf("Text = %q", got)
	}
}
