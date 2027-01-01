package policy_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/policy/core"
)

func TestPermit(t *testing.T) {
	t.Parallel()
	o := []policy.Obligation{{Type: "approval.require"}, {Type: "credential.use"}}
	all := []string{"credential.use", "approval.require"}
	tests := []struct {
		name     string
		effect   policy.Effect
		handled  []string
		plain    error
		approved error
	}{
		{"none", policy.EffectNone, all, policy.ErrDenied, policy.ErrDenied},
		{"deny", policy.EffectDeny, all, policy.ErrDenied, policy.ErrDenied},
		{"unknown effect", 9, all, policy.ErrDenied, policy.ErrDenied},
		{"approval", policy.EffectRequireApproval, all, policy.ErrApprovalRequired, nil},
		{"allow", policy.EffectAllow, all, nil, nil},
		{"unhandled", policy.EffectAllow, all[:1], policy.ErrUnhandledObligation, policy.ErrUnhandledObligation},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := policy.Decision{Effect: tt.effect, Obligations: o, Advice: []policy.Obligation{{Type: "other"}}}
			if err := d.Permit(tt.handled...); !errors.Is(err, tt.plain) {
				t.Errorf("Permit = %v, want %v", err, tt.plain)
			}
			if err := d.PermitApproved(tt.handled...); !errors.Is(err, tt.approved) {
				t.Errorf("PermitApproved = %v, want %v", err, tt.approved)
			}
		})
	}
}

func TestDecisionJSON(t *testing.T) {
	t.Parallel()
	d := policy.Decision{Effect: policy.EffectRequireApproval, Revision: "r", Reasons: []policy.Reason{{Layer: "l", Effect: policy.EffectAllow}}}
	b, err := json.Marshal(d)
	const want = `{"effect":"require_approval","reasons":[{"layer":"l","effect":"allow"}],"revision":"r"}`
	if err != nil || string(b) != want {
		t.Fatalf("%s %v", b, err)
	}
	var got policy.Decision
	if err := json.Unmarshal(b, &got); err != nil || got.Effect != d.Effect {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"effect":"maybe"}`), &got); err == nil {
		t.Error("unknown effect decoded")
	}
	if _, err := json.Marshal(policy.Effect(9)); err == nil || policy.Effect(9).String() != "Effect(9)" {
		t.Error("unknown effect encoded")
	}
}

func TestObserver(t *testing.T) {
	t.Parallel()
	var got []policy.Evaluation
	now := time.Unix(0, 0)
	e := newEngine(t,
		policy.WithClock(func() time.Time { now = now.Add(time.Second); return now }),
		policy.WithObserver(func(_ context.Context, ev policy.Evaluation) { got = append(got, ev) }),
	)
	// The failure of a rule another one decided over is still reported.
	p := compile(t, e, grant(policy.Policy{ID: "p", Rules: []policy.Rule{
		rule("broken", "broken", policy.EffectAllow), rule("deny", "true", policy.EffectDeny),
	}}), flags("broken"))
	d, err := p.Evaluate(t.Context(), map[string]any{})
	if err != nil || d.Effect != policy.EffectDeny {
		t.Fatal(d, err)
	}
	if len(got) != 1 || len(got[0].Failures) != 1 || got[0].Effect != policy.EffectDeny ||
		got[0].Revision != p.Revision() || got[0].Duration <= 0 || got[0].Err != nil {
		t.Fatalf("%+v", got)
	}
	if want := `layer "base", policy "p", rule "broken", when at 1:1: missing attribute broken`; got[0].Failures[0].Error() != want {
		t.Errorf("%q", got[0].Failures[0].Error())
	}
}
