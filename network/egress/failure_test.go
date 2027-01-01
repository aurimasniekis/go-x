package egress_test

import (
	"context"
	"errors"
	"testing"
	"time"

	approval "github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/clock"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/live"
)

func allowAll(tb testing.TB) *egress.Rules {
	tb.Helper()
	return compile(tb, grant(pol("all", allow("all", ""))))
}

// refuses checks that every way into d fails with the error.
func refuses(t *testing.T, d *egress.Decider, want error) {
	t.Helper()
	connect, request := connectOp(host), requestOp("GET", "/")
	for _, op := range []*gateway.Operation{&connect, &request} {
		for _, first := range []bool{true, false} {
			v, err := d.Decide(t.Context(), *op, first)
			if !errors.Is(err, want) || v.Allow || v.Passthrough {
				t.Errorf("Decide %s first=%t: got %+v, %v, want %v", op.Protocol, first, v, err, want)
			}
		}
	}
	if r, err := d.Resolve(t.Context(), identity(), host); !errors.Is(err, want) || r.Allow {
		t.Errorf("Resolve: got %+v, %v, want %v", r, err, want)
	}
}

func TestMissingEmergencyDocumentRefuses(t *testing.T) {
	t.Parallel()
	if _, err := egress.New(serve(allowAll(t)), nil); !errors.Is(err, egress.ErrInvalidOption) {
		t.Errorf("nil emergency source: %v", err)
	}
	if _, err := egress.New(nil, serve(emergency(t))); !errors.Is(err, egress.ErrInvalidOption) {
		t.Errorf("nil rules source: %v", err)
	}
	unloaded, err := live.New(func(context.Context, uint64) (live.Snapshot[*egress.Rules], error) {
		return live.Snapshot[*egress.Rules]{}, errors.New("no such document")
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, source := range map[string]egress.Source{
		"never loaded":   unloaded,
		"no value":       serve(nil),
		"zero rules":     serve(&egress.Rules{}),
		"ordinary rules": serve(allowAll(t)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, err := egress.New(serve(allowAll(t)), source)
			if err != nil {
				t.Fatal(err)
			}
			refuses(t, d, egress.ErrPolicyUnavailable)
		})
	}
	t.Run("the emergency document as the rules", func(t *testing.T) {
		t.Parallel()
		refuses(t, decider(t, emergency(t)), egress.ErrPolicyUnavailable)
	})
}

// Each source has its own maximum age, and the default is one minute.
func TestStaleRulesRefuse(t *testing.T) {
	t.Parallel()
	loaded := func(c clock.Clock, rules *egress.Rules, opts ...live.Option) *live.Value[*egress.Rules] {
		failing := false
		v, err := live.New(func(context.Context, uint64) (live.Snapshot[*egress.Rules], error) {
			if failing {
				return live.Snapshot[*egress.Rules]{}, errors.New("source is down")
			}
			failing = true
			return live.Snapshot[*egress.Rules]{Value: rules, Sequence: 1}, nil
		}, append(opts, live.WithClock(c))...)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := v.GetFresh(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
		return v
	}
	rulesClock, emergencyClock := clock.NewFake(time.Unix(1000, 0)), clock.NewFake(time.Unix(1000, 0))
	d, err := egress.New(loaded(rulesClock, allowAll(t)),
		loaded(emergencyClock, emergency(t), live.WithMaxAge(10*time.Second), live.WithInterval(time.Second)))
	if err != nil {
		t.Fatal(err)
	}
	if !decide(t, d, requestOp("GET", "/"), true).Allow {
		t.Fatal("fresh rules do not allow")
	}
	emergencyClock.Advance(11 * time.Second)
	refuses(t, d, live.ErrStale)
	refuses(t, d, egress.ErrPolicyUnavailable)

	d, err = egress.New(loaded(rulesClock, allowAll(t)), serve(emergency(t)))
	if err != nil {
		t.Fatal(err)
	}
	rulesClock.Advance(time.Minute + time.Second)
	refuses(t, d, live.ErrStale)
}

func TestDomains(t *testing.T) {
	t.Parallel()
	blue := serve(allowAll(t))
	domains := func(id gateway.Identity) (egress.Source, error) {
		switch id.Tenant {
		case "blue":
			return blue, nil
		case "green":
			return serve(compile(t, grant(pol("none")))), nil
		case "red":
			return nil, nil //nolint:nilnil // the broken function under test
		}
		return nil, errors.New("unknown tenant")
	}
	d := decider(t, allowAll(t), egress.WithDomains(domains))
	for tenant, want := range map[string]bool{"blue": true, "green": false} {
		op := requestOp("GET", "/")
		op.Identity.Tenant = tenant
		if got := decide(t, d, op, true).Allow; got != want {
			t.Errorf("%s: allowed %t", tenant, got)
		}
	}
	for _, tenant := range []string{"red", "black"} {
		op := requestOp("GET", "/")
		op.Identity.Tenant = tenant
		if v, err := d.Decide(t.Context(), op, true); !errors.Is(err, egress.ErrPolicyUnavailable) || v.Allow {
			t.Errorf("%s: %+v, %v", tenant, v, err)
		}
	}
	blue.set(nil, live.ErrStale)
	refuses(t, d, live.ErrStale)
}

func TestNoDecisionRefuses(t *testing.T) {
	t.Parallel()
	for name, rules := range map[string]*egress.Rules{
		"a missing attribute": compile(t, grant(pol("p", allow("r", `subject.attributes.nothing == "x"`))), guard("g", pol("g", deny("r", `subject.attributes.nothing == "x"`)))),
		"two credentials": compile(t, grant(pol("p", allow("a", "", credentialUse("a")), allow("b", "", credentialUse("b")))),
			guard("g", pol("g", allow("a", "", credentialUse("a")), allow("b", "", credentialUse("b"))))),
		"two demands": compile(t, grant(pol("p", allow("a", ""))),
			guard("g", pol("g", allow("a", "", tlsMode(egress.TLSInspect)), allow("b", "", tlsMode(egress.TLSPassthrough))))),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			refuses(t, decider(t, rules), egress.ErrIndeterminate)
		})
	}
	t.Run("the emergency document and the rules demand different handling", func(t *testing.T) {
		t.Parallel()
		d, err := egress.New(
			serve(compile(t, grant(pol("p", allow("a", "", tlsMode(egress.TLSInspect)))), guard("g", pol("g", allow("a", "", tlsMode(egress.TLSInspect)))))),
			serve(emergency(t, pol("e", allow("a", "", tlsMode(egress.TLSPassthrough))))))
		if err != nil {
			t.Fatal(err)
		}
		refuses(t, d, egress.ErrIndeterminate)
	})
}

// An obligation that nothing here carries out never gets as far as a decision.
func TestUnknownObligationDoesNotCompile(t *testing.T) {
	t.Parallel()
	set := policy.Set{Layers: []policy.Layer{grant(pol("all", allow("all", "", obligation("mask.response", nil))))}}
	for name, opts := range map[string][]policy.Option{
		"unregistered":                 nil,
		"registered by an application": {policy.WithObligationType("mask.response", nil, policy.Repeat)},
	} {
		if r, err := egress.Compile(t.Context(), set, opts...); !errors.Is(err, egress.ErrInvalidRules) || r != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestBadObligationParametersDoNotCompile(t *testing.T) {
	t.Parallel()
	for name, o := range map[string]policy.Obligation{
		"mode":            tlsMode("open"),
		"empty reference": credentialUse(""),
		"negative limit":  obligation(egress.ObligationBodyLimit, map[string]any{"max": -1}),
		"no approvers":    approvers(""),
		"zero count":      approvers("a", "count", 0),
		"bad duration":    approvers("a", "valid_for", "soon"),
		"bad strategy":    approvers("a", "invalidation", "never"),
	} {
		_, err := egress.Compile(t.Context(), policy.Set{Layers: []policy.Layer{grant(pol("p", allow("r", "", o)))}})
		if !errors.Is(err, egress.ErrInvalidRules) {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err := egress.Compile(t.Context(), policy.Set{Layers: []policy.Layer{grant(pol("p", allow("r", "nothing.here")))}})
	if !errors.Is(err, egress.ErrInvalidRules) || !errors.Is(err, policy.ErrInvalidPolicy) {
		t.Errorf("unknown attribute: %v", err)
	}
}

func TestUnknownOperationsAreRefused(t *testing.T) {
	t.Parallel()
	d := decider(t, allowAll(t))
	for name, change := range map[string]func(*gateway.Operation){
		"an unknown entry":     func(op *gateway.Operation) { op.Entry = "transparent" },
		"no entry":             func(op *gateway.Operation) { op.Entry = "" },
		"websocket":            func(op *gateway.Operation) { op.Protocol = gateway.ProtocolWebSocket },
		"an unknown protocol":  func(op *gateway.Operation) { op.Protocol = "quic" },
		"no identity":          func(op *gateway.Operation) { op.Identity.ID = "" },
		"no host":              func(op *gateway.Operation) { op.Host = "" },
		"no port":              func(op *gateway.Operation) { op.Port = 0 },
		"no method":            func(op *gateway.Operation) { op.Method = "" },
		"not inspected":        func(op *gateway.Operation) { op.Inspected = false },
		"no flow":              func(op *gateway.Operation) { op.FlowID = "" },
		"an unknown scheme":    func(op *gateway.Operation) { op.Scheme = "ftp" },
		"a connection's parts": func(op *gateway.Operation) { op.Protocol = gateway.ProtocolConnect },
	} {
		op := requestOp("GET", "/")
		change(&op)
		if v, err := d.Decide(t.Context(), op, true); !errors.Is(err, egress.ErrUnsupported) || v.Allow {
			t.Errorf("%s: %+v, %v", name, v, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if v, err := d.Decide(ctx, requestOp("GET", "/"), true); !errors.Is(err, context.Canceled) || v.Allow {
		t.Errorf("ended context: %+v, %v", v, err)
	}
	if r, err := d.Resolve(ctx, identity(), host); !errors.Is(err, context.Canceled) || r.Allow {
		t.Errorf("ended context: %+v, %v", r, err)
	}
	var zero egress.Decider
	if v, err := zero.Decide(t.Context(), requestOp("GET", "/"), true); !errors.Is(err, egress.ErrPolicyUnavailable) || v.Allow {
		t.Errorf("zero Decider: %+v, %v", v, err)
	}
}

// broken is an approval store that stops answering.
type broken struct {
	egress.Approvals

	request, consume, get error
}

var errDown = errors.New("store is down")

func (b *broken) Request(ctx context.Context, op approval.Operation, req approval.Requirement) (approval.Request, error) {
	if b.request != nil {
		return approval.Request{}, b.request
	}
	return b.Approvals.Request(ctx, op, req)
}

func (b *broken) Consume(ctx context.Context, id string, op approval.Operation, req approval.Requirement) (approval.Request, error) {
	if b.consume != nil {
		return approval.Request{}, b.consume
	}
	return b.Approvals.Consume(ctx, id, op, req)
}

func (b *broken) Get(ctx context.Context, id string) (approval.Request, error) {
	if b.get != nil {
		return approval.Request{}, b.get
	}
	return b.Approvals.Get(ctx, id)
}

func TestApprovalStoreDownRefuses(t *testing.T) {
	t.Parallel()
	m := manager(t)
	store := &broken{Approvals: m}
	d := decider(t, writesNeedApproval(t), egress.WithApprovals(store))
	op := requestOp("POST", "/items")

	store.request = errDown
	fails := func(first bool) {
		t.Helper()
		if v, err := d.Decide(t.Context(), op, first); !errors.Is(err, egress.ErrApprovals) || !errors.Is(err, errDown) || v.Allow {
			t.Fatalf("got %+v, %v", v, err)
		}
	}
	fails(true)
	store.request = nil
	v := decide(t, d, op, true)
	approve(t, m, v.Details[egress.DetailApprovalID], "maria")
	store.consume = errDown
	fails(true)
	store.consume = nil
	if !decide(t, d, op, true).Allow {
		t.Fatal("not allowed once the store is back")
	}
	store.get = errDown
	fails(false)
}

func writesNeedApproval(tb testing.TB) *egress.Rules {
	tb.Helper()
	return compile(tb, grant(pol("api",
		allow("read", `action == "http.request" && request.method == "GET"`),
		rule("write", `action == "http.request" && request.method != "GET"`, policy.EffectRequireApproval, approvers("maintainers")),
	)))
}
