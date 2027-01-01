package egress_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	approval "github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/clock"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

func writes(tb testing.TB, obligations ...policy.Obligation) *egress.Rules {
	tb.Helper()
	return compile(tb, grant(pol("api", rule("w", "action == \"http.request\"", policy.EffectRequireApproval, obligations...))))
}

// What a flow spent has to keep meeting what the rules ask now.
func TestSpentApprovalAgainstNewRules(t *testing.T) {
	t.Parallel()
	onAny := string(approval.InvalidateOnAnyChange)
	material := string(approval.InvalidateOnMaterialChange)
	onChange := string(approval.InvalidateOnChange)
	a := func(x ...any) policy.Obligation { return approvers("maintainers", x...) }
	s := func(x ...any) policy.Obligation { return approvers("security", x...) }
	m := func(x ...any) policy.Obligation { return a(append([]any{"invalidation", material}, x...)...) }
	set := func(o ...policy.Obligation) []policy.Obligation { return o }
	cases := []struct {
		name          string
		before, after []policy.Obligation
		use           int           // which use the flow was; 0 is the first
		age           time.Duration // between the use and the change
		keeps         bool
	}{
		{name: "another group", before: set(a()), after: set(s())},
		{name: "group added", before: set(a()), after: set(a(), s())},
		{name: "group dropped", before: set(a(), s()), after: set(a()), keeps: true},
		{name: "groups reordered", before: set(a(), s()), after: set(s(), a()), keeps: true},
		{name: "count raised", before: set(a()), after: set(a("count", 2))},
		{name: "count lowered", before: set(a("count", 2)), after: set(a()), keeps: true},
		{name: "min_groups not met", before: set(a()), after: set(a("min_groups", 2))},
		{name: "min_groups met by steps", before: set(a(), s()), after: set(a("min_groups", 2), s()), keeps: true},
		{name: "uses lowered, first use", before: set(a("uses", 3)), after: set(a()), keeps: true},
		{name: "uses lowered, second use", before: set(a("uses", 3)), after: set(a()), use: 2},
		{name: "originator excluded", before: set(a()), after: set(a("exclude_originator", true))},
		{name: "owner excluded", before: set(a()), after: set(a("exclude_owner", true))},
		{name: "distinct approvers", before: set(a()), after: set(a("distinct_approvers", true))},
		{name: "self approval withdrawn", before: set(a("allow_self_approval", true)), after: set(a())},
		{name: "unchanged, expired long ago", before: set(a()), after: set(a()), age: time.Hour, keeps: true},
		{name: "unchanged, expired with uses left", before: set(a("uses", 3)), after: set(a("uses", 3)), age: time.Hour, keeps: true},
		{name: "decide_in changed", before: set(m()), after: set(m("decide_in", "5m")), keeps: true},
		{name: "second strategy of the spent", before: set(m(), s("invalidation", onAny)), after: set(a(), s("uses", 2))},
		{name: "second strategy of the current", before: set(a(), s()), after: set(m(), s("invalidation", onAny))},
		{name: "on_change, same digest", before: set(a("invalidation", onChange)), after: set(a("invalidation", onChange)), keeps: true},
		{name: "material: uses raised", before: set(m()), after: set(m("uses", 2))},
		{name: "material: validity raised", before: set(m()), after: set(m("valid_for", "1h"))},
		{name: "material: count lowered", before: set(m("count", 2)), after: set(m())},
		{name: "material: group dropped", before: set(m(), s()), after: set(m())},
		{name: "material: min_groups dropped", before: set(m("min_groups", 1)), after: set(m())},
		{name: "material: originator no longer excluded", before: set(m("exclude_originator", true)), after: set(m())},
		{name: "material: owner no longer excluded", before: set(m("exclude_owner", true)), after: set(m())},
		{name: "material: distinct dropped", before: set(m("distinct_approvers", true)), after: set(m())},
		{name: "material: self approval allowed", before: set(m()), after: set(m("allow_self_approval", true))},
		{name: "material: permission changed", before: set(m()), after: set(m(), obligation(egress.ObligationAudit, nil))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tick := clock.NewFake(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
			manager, err := approval.New(approval.NewMemoryStore(), members, approval.WithClock(tick))
			if err != nil {
				t.Fatal(err)
			}
			src := serve(writes(t, tc.before...))
			d, err := egress.New(src, serve(emergency(t)), egress.WithApprovals(manager), egress.WithClock(tick))
			if err != nil {
				t.Fatal(err)
			}
			op := requestOp("POST", "/items")
			id := decide(t, d, op, true).Details[egress.DetailApprovalID]
			for _, who := range []string{"maria", "marek", "sam"} {
				_, _ = manager.Decide(t.Context(), id, approval.Vote{Actor: who, Approve: true})
			}
			for i := range max(tc.use, 1) {
				op.FlowID = "flw_" + strings.Repeat("i", i+1)
				if v := decide(t, d, op, true); !v.Allow {
					t.Fatalf("not spent: %+v", v)
				}
			}
			// Re-decisions keep the flow remembered.
			for left := tc.age; left > 0; left -= time.Minute {
				tick.Advance(time.Minute)
				decide(t, d, op, false)
			}
			src.set(writes(t, tc.after...), nil)
			if v := decide(t, d, op, false); v.Allow != tc.keeps {
				t.Errorf("keeps %v: %+v", v.Allow, v)
			}
		})
	}
}

// The flow keeps what the approval was collected under, not only what was asked
// when it was used, and the other way round.
func TestSpentApprovalKeepsBothRequirements(t *testing.T) {
	t.Parallel()
	material := []any{"invalidation", string(approval.InvalidateOnMaterialChange)}
	limited := func(t *testing.T, limit int, extra ...any) *egress.Rules {
		t.Helper()
		return writes(t, approvers("maintainers", extra...), obligation(egress.ObligationBodyLimit, map[string]any{"max": limit}))
	}
	cases := []struct {
		name                 string
		filed, used, changed func(*testing.T) *egress.Rules
		votes                []string
		keeps                bool
	}{
		{
			name:    "a strategy dropped before the use still applies",
			filed:   func(t *testing.T) *egress.Rules { t.Helper(); return limited(t, 10, material...) },
			used:    func(t *testing.T) *egress.Rules { t.Helper(); return limited(t, 10) },
			changed: func(t *testing.T) *egress.Rules { t.Helper(); return limited(t, 1000) },
			votes:   []string{"maria"},
		},
		{
			name:    "votes collected but no longer asked at the use still count",
			filed:   func(t *testing.T) *egress.Rules { t.Helper(); return limited(t, 10, "count", 2) },
			used:    func(t *testing.T) *egress.Rules { t.Helper(); return limited(t, 10) },
			changed: func(t *testing.T) *egress.Rules { t.Helper(); return limited(t, 10, "count", 2) },
			votes:   []string{"maria", "marek"},
			keeps:   true,
		},
		{
			name:    "what was added before the use and met is not new",
			filed:   func(t *testing.T) *egress.Rules { t.Helper(); return limited(t, 10, "allow_self_approval", true) },
			used:    func(t *testing.T) *egress.Rules { t.Helper(); return limited(t, 10, "exclude_owner", true) },
			changed: func(t *testing.T) *egress.Rules { t.Helper(); return limited(t, 10, "exclude_owner", true) },
			votes:   []string{"maria"},
			keeps:   true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := manager(t)
			src := serve(tc.filed(t))
			d, err := egress.New(src, serve(emergency(t)), egress.WithApprovals(m))
			if err != nil {
				t.Fatal(err)
			}
			op := requestOp("POST", "/items")
			id := decide(t, d, op, true).Details[egress.DetailApprovalID]
			for _, who := range tc.votes {
				approve(t, m, id, who)
			}
			src.set(tc.used(t), nil)
			if v := decide(t, d, op, true); !v.Allow {
				t.Fatalf("not spent: %+v", v)
			}
			src.set(tc.changed(t), nil)
			if v := decide(t, d, op, false); v.Allow != tc.keeps {
				t.Errorf("keeps %v: %+v", v.Allow, v)
			}
		})
	}
}

// The validity, the uses and the permission are those asked at use, not those
// the approval was filed with.
func TestSpentApprovalMeasuresFromTheUse(t *testing.T) {
	t.Parallel()
	audit := obligation(egress.ObligationAudit, nil)
	material := string(approval.InvalidateOnMaterialChange)
	set := func(t *testing.T, validFor string, uses int, extra ...policy.Obligation) *egress.Rules {
		t.Helper()
		return writes(t, append([]policy.Obligation{approvers("maintainers", "valid_for", validFor, "uses", uses)}, extra...)...)
	}
	strategy := approvers("maintainers", "invalidation", material, "valid_for", "1h", "uses", 3)
	cases := map[string]struct {
		changed func(*testing.T) *egress.Rules
		age     time.Duration
	}{
		"validity shortened": {changed: func(t *testing.T) *egress.Rules { t.Helper(); return set(t, "30m", 3, audit) }, age: 40 * time.Minute},
		"uses as filed": {changed: func(t *testing.T) *egress.Rules {
			t.Helper()
			return writes(t, strategy, approvers("maintainers", "uses", 1, "valid_for", "1h"), audit)
		}},
		"permission as filed": {changed: func(t *testing.T) *egress.Rules { t.Helper(); return writes(t, strategy) }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tick := clock.NewFake(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
			m, err := approval.New(approval.NewMemoryStore(), members, approval.WithClock(tick))
			if err != nil {
				t.Fatal(err)
			}
			src := serve(set(t, "10m", 1))
			d, err := egress.New(src, serve(emergency(t)), egress.WithApprovals(m), egress.WithClock(tick))
			if err != nil {
				t.Fatal(err)
			}
			op := requestOp("POST", "/items")
			approve(t, m, decide(t, d, op, true).Details[egress.DetailApprovalID], "maria")
			src.set(set(t, "1h", 3, audit), nil)
			if v := decide(t, d, op, true); !v.Allow {
				t.Fatalf("not spent: %+v", v)
			}
			for left := tc.age; left > 0; left -= time.Minute {
				tick.Advance(time.Minute)
				if v := decide(t, d, op, false); !v.Allow {
					t.Fatalf("cut without a change: %+v", v)
				}
			}
			src.set(tc.changed(t), nil)
			if v := decide(t, d, op, false); v.Allow {
				t.Errorf("kept: %+v", v)
			}
		})
	}
}

// A demand for passthrough does not undo that a rule also asks for something a
// tunnel cannot carry out.
func TestEveryObligationOfARuleCounts(t *testing.T) {
	t.Parallel()
	audit := obligation(egress.ObligationAudit, nil)
	passthrough := tlsMode(egress.TLSPassthrough)
	for name, obligations := range map[string][]policy.Obligation{
		"before": {audit, passthrough},
		"after":  {passthrough, audit},
	} {
		d := decider(t, compile(t, grant(
			pol("t", allow("t", "action == \"network.connect\"", passthrough)),
			pol("r", allow("r", "action == \"http.request\"", obligations...)),
		)), egress.WithTLSMode(gateway.TLSSelective))
		if v := decide(t, d, connectOp(host), true); v.Code != egress.CodeTunnel {
			t.Errorf("audit %s the demand: %+v", name, v)
		}
	}
}

func TestMoreHostLiterals(t *testing.T) {
	t.Parallel()
	for _, when := range []string{
		`destination.host in ["api.example.com."]`,
		`destination.host in ["api.example.com:443"]`,
		`destination?.host == "API.example.com"`,
		`"API.example.com" == destination?.host`,
		`(destination.host ?? "") == "API.example.com"`,
		`(destination?.host ?? "") in ["API.example.com"]`,
		`destination?.host startsWith "API"`,
		`destination.host endsWith ".example.com."`,
		`glob("*.example.com.", destination.host)`,
		`hostMatches("*.example.com.", destination?.host)`,
	} {
		_, err := egress.CompileEmergency(t.Context(), []policy.Policy{pol("p", deny("d", when))})
		if !errors.Is(err, egress.ErrInvalidRules) {
			t.Errorf("%s: %v", when, err)
		}
	}
	for _, when := range []string{
		`destination?.host == "api.example.com"`,
		`(destination.host ?? "") != ""`,
		`destination.host startsWith "api."`,
		`destination.host contains ".example."`,
		`destination.host endsWith ".example.com"`,
		`glob("*.example.com", destination.host)`,
	} {
		if _, err := egress.CompileEmergency(t.Context(), []policy.Policy{pol("p", deny("d", when))}); err != nil {
			t.Errorf("%s: %v", when, err)
		}
	}
}

func TestWarningsSayOnlyWhatConnectDoes(t *testing.T) {
	t.Parallel()
	for _, when := range []string{
		`action == "network.connect"`,
		`action in ["network.connect", "http.request"]`,
	} {
		got := compile(t, grant(pol("p", rule("r", when, policy.EffectRequireApproval, approvers("x"))))).Warnings()
		want := `layer "grants", policy "p", rule "r": on network.connect require_approval, approval.require has no effect ` +
			`on an inspected connection (and refuses a tunnel)`
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s: %q", when, got)
		}
	}
}
