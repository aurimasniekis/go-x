package audit_test

import (
	"net/netip"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
)

func TestContext(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if _, ok := audit.ActorFrom(ctx); ok {
		t.Error("ActorFrom on a bare context reports an actor")
	}
	if !audit.MetaFrom(ctx).IsZero() {
		t.Error("MetaFrom on a bare context is not zero")
	}
	a := audit.Actor{Kind: audit.KindService, ID: "svc"}
	if got, ok := audit.ActorFrom(audit.WithActor(ctx, a)); !ok || got != a {
		t.Errorf("ActorFrom = %+v, %v", got, ok)
	}

	ip := netip.MustParseAddr("198.51.100.7")
	ctx = audit.WithMeta(ctx, audit.Meta{RequestID: "r1", Via: "http"})
	ctx = audit.WithMeta(ctx, audit.Meta{IP: ip, Via: "mcp"})
	want := audit.Meta{RequestID: "r1", IP: ip, Via: "mcp"}
	if got := audit.MetaFrom(ctx); got != want {
		t.Errorf("merged meta = %+v, want %+v", got, want)
	}
}

func TestIsZeroAndValid(t *testing.T) {
	t.Parallel()
	if !(audit.Actor{}).IsZero() || (audit.Actor{ID: "x"}).IsZero() {
		t.Error("Actor.IsZero")
	}
	if !(audit.Target{}).IsZero() || (audit.Target{Kind: "x"}).IsZero() {
		t.Error("Target.IsZero")
	}
	for _, o := range []audit.Outcome{audit.OutcomeSuccess, audit.OutcomeFailure, audit.OutcomeDenied} {
		if !o.Valid() {
			t.Errorf("%q not valid", o)
		}
	}
	for _, o := range []audit.Outcome{"", "error", "SUCCESS"} {
		if o.Valid() {
			t.Errorf("%q valid", o)
		}
	}
}
