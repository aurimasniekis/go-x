package egress_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"reflect"
	"testing"
	"time"

	approval "github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/clock"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

const toUpgrade = toHost + " && request.websocket"

// grant2 is a second grant layer.
func grant2(policies ...policy.Policy) policy.Layer {
	return policy.Layer{Name: "more", Mode: policy.Grant, Policies: policies}
}

// restrictions put a rule that only restricts into a guard layer of the rules,
// or into the emergency document.
func restrictions(r policy.Rule) map[string]func(testing.TB) (rules, stop *egress.Rules) {
	open := grant(pol("api", allow("a", toHost, webSocketAllow())))
	return map[string]func(testing.TB) (*egress.Rules, *egress.Rules){
		"guard": func(tb testing.TB) (*egress.Rules, *egress.Rules) {
			tb.Helper()
			return compile(tb, open, guard("g", pol("p", r))), emergency(tb)
		},
		"emergency": func(tb testing.TB) (*egress.Rules, *egress.Rules) {
			tb.Helper()
			return compile(tb, open), emergency(tb, pol("p", r))
		},
	}
}

// watched reports every re-decision of an ordinary request.
type watched struct {
	gateway.Decider
	again chan struct{}
}

func (w watched) Decide(ctx context.Context, op gateway.Operation, first bool) (gateway.Verdict, error) {
	v, err := w.Decider.Decide(ctx, op, first)
	if !first && op.Protocol == gateway.ProtocolHTTP {
		select {
		case w.again <- struct{}{}:
		default:
		}
	}
	return v, err
}

// A guard layer and the emergency document stop, or ask an approval for, the
// WebSockets of a host alone: before they open, and while they are open, when
// an ordinary request of the same host runs on.
func TestRestrictOnlyWebSocketsThroughTheGateway(t *testing.T) {
	t.Parallel()
	denial := deny("d", toUpgrade)
	approval := rule("d", toUpgrade, policy.EffectRequireApproval, approvers("maintainers"))
	for kind, r := range map[string]policy.Rule{"deny": denial, "approval": approval} {
		for where, build := range restrictions(r) {
			t.Run(kind+" in "+where, func(t *testing.T) {
				t.Parallel()
				restricted, stop := build(t)
				open := socketRules(t)
				src, emg := serve(open), serve(emergency(t))
				d, err := egress.New(src, emg, egress.WithApprovals(manager(t)))
				if err != nil {
					t.Fatal(err)
				}
				release := make(chan struct{})
				again := make(chan struct{}, 1)
				e := newEnv(t, watched{d, again}, func(w http.ResponseWriter, req *http.Request) {
					if req.Header.Get("Upgrade") != "" {
						echo(w, req)
						return
					}
					_, _ = io.WriteString(w, "one\n")
					_ = http.NewResponseController(w).Flush()
					if req.URL.Path == "/stream" {
						<-release
					}
					_, _ = io.WriteString(w, "two\n")
				})
				t.Cleanup(func() { close(release) })

				socket := e.through(t)
				status, r := upgrade(t, socket, e.up.TLSAddr())
				if status != http.StatusSwitchingProtocols {
					t.Fatalf("before the restriction: %d", status)
				}
				says(t, socket, r, "hello")
				plain := e.through(t)
				if _, err := io.WriteString(plain, "GET /stream HTTP/1.1\r\nHost: "+e.up.TLSAddr()+"\r\n\r\n"); err != nil {
					t.Fatal(err)
				}
				resp, err := http.ReadResponse(bufio.NewReader(plain), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				body := bufio.NewReader(resp.Body)
				line := func(want string) {
					t.Helper()
					if got, err := body.ReadString('\n'); got != want {
						t.Fatalf("stream: %q, %v", got, err)
					}
				}
				line("one\n")

				src.set(restricted, nil)
				emg.set(stop, nil)
				e.gateway.Invalidate()
				_, err = io.Copy(io.Discard, r)
				if timeout, ok := errors.AsType[net.Error](err); ok && timeout.Timeout() {
					t.Fatalf("the WebSocket stayed open: %v", err)
				}
				select {
				case <-again:
				case <-time.After(20 * time.Second):
					t.Fatal("the request was not decided again")
				}
				release <- struct{}{}
				line("two\n")

				if status, _ := upgrade(t, e.through(t), e.up.TLSAddr()); status != http.StatusForbidden {
					t.Errorf("upgrade under the restriction: %d", status)
				}
				if status, err := get(e.through(t), e.up.TLSAddr(), "/"); status != http.StatusOK {
					t.Errorf("request under the restriction: %d, %v", status, err)
				}
			})
		}
	}
}

// An approval can be asked of upgrades alone.
func TestApprovalOnlyForUpgrades(t *testing.T) {
	t.Parallel()
	for where, build := range restrictions(rule("d", toUpgrade, policy.EffectRequireApproval, approvers("maintainers"))) {
		t.Run(where, func(t *testing.T) {
			t.Parallel()
			m := manager(t)
			rules, stop := build(t)
			d, err := egress.New(serve(rules), serve(stop), egress.WithApprovals(m))
			if err != nil {
				t.Fatal(err)
			}
			if v := decide(t, d, requestOp("GET", "/ws"), true); !v.Allow || v.AuditRequired {
				t.Errorf("ordinary request: %+v", v)
			}
			v := decide(t, d, upgradeOp(), true)
			if v.Code != egress.CodeApprovalRequired {
				t.Fatalf("upgrade: %+v", v)
			}
			approve(t, m, v.Details[egress.DetailApprovalID], "maria")
			if v := decide(t, d, upgradeOp(), true); !v.Allow || !v.Upgrade {
				t.Errorf("approved upgrade: %+v", v)
			}
		})
	}
}

// request.websocket allows nothing without the obligation.
func TestWebSocketAttributeAllowsNothing(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant(pol("api", allow("a", toUpgrade)))))
	if v := decide(t, d, upgradeOp(), true); v.Code != egress.CodeWebSocket {
		t.Errorf("got %+v", v)
	}
}

// In a tunnel there is no request, so a rule that reads request.websocket for
// the host fails, which refuses the tunnel, also when it is decided again.
func TestWebSocketAttributeInATunnel(t *testing.T) {
	t.Parallel()
	pass := grant(pol("t", allow("c", "action == \"network.connect\"", tlsMode(egress.TLSPassthrough))))
	conditions := []string{
		"request.websocket", "!request.websocket", "request.websocket == false", "request.websocket != true",
	}
	for _, condition := range conditions {
		when := toHost + " && " + condition
		cases := map[string]*egress.Rules{
			"guard deny": compile(t, pass, guard("g", pol("p", deny("d", when)))),
			"guard approval": compile(t, pass, guard("g", pol("p",
				rule("d", when, policy.EffectRequireApproval, approvers("maintainers"))))),
			"grant": compile(t, pass, grant2(pol("w", allow("w", when, webSocketAllow())))),
		}
		for name, rules := range cases {
			d := decider(t, rules, egress.WithTLSMode(gateway.TLSSelective))
			for _, first := range []bool{true, false} {
				if v := decide(t, d, connectOp(host), first); v.Code != egress.CodeTunnel {
					t.Errorf("%s, %s, first %v: %+v", name, condition, first, v)
				}
				if v := decide(t, d, connectOp("other.example.com"), first); !v.Passthrough {
					t.Errorf("%s, %s, another host: %+v", name, condition, v)
				}
			}
		}
		d, err := egress.New(serve(compile(t, pass)), serve(emergency(t, pol("p", deny("d", when)))),
			egress.WithTLSMode(gateway.TLSSelective))
		if err != nil {
			t.Fatal(err)
		}
		if v := decide(t, d, connectOp(host), false); v.Code != egress.CodeTunnel {
			t.Errorf("emergency, %s: %+v", condition, v)
		}
	}
}

// A tunnel is opaque: an ordinary allow of one carries a WebSocket unseen.
func TestWebSocketInATunnelNeedsNoObligation(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant(pol("api", allow("a", "destination.host == \"api.example.com\"")))),
		egress.WithTLSMode(gateway.TLSPassthrough))
	e := newEnv(t, d, echo, byAddress(), gateway.WithTLSMode(gateway.TLSPassthrough))
	const port = 5432
	address := e.serveTransparent(t, port, gateway.Transparent{
		Services: map[uint16]gateway.Service{},
		Forwards: map[uint16]string{port: e.up.Addr()},
	})
	c := dial(t, address)
	status, r := upgrade(t, c, e.up.Addr())
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("status %d", status)
	}
	says(t, c, r, "unseen")
}

// Without websocket.allow an upgrade is refused before an approval is filed.
func TestWebSocketWithoutTheObligationFilesNoApproval(t *testing.T) {
	t.Parallel()
	m := manager(t)
	d := decider(t, compile(t, grant(pol("api",
		rule("w", toHost, policy.EffectRequireApproval, approvers("maintainers"))))), egress.WithApprovals(m))
	if v := decide(t, d, upgradeOp(), true); v.Code != egress.CodeWebSocket || v.Upgrade {
		t.Errorf("got %+v", v)
	}
	if filed, err := m.List(t.Context(), approval.Filter{Tenant: "blue"}); err != nil || len(filed) != 0 {
		t.Errorf("filed %d, %v", len(filed), err)
	}
}

func TestWebSocketIncompleteOperation(t *testing.T) {
	t.Parallel()
	d := decider(t, socketRules(t))
	cases := map[string]func(*gateway.Operation){
		"no path":       func(o *gateway.Operation) { o.Path = "" },
		"no flow":       func(o *gateway.Operation) { o.FlowID = "" },
		"not inspected": func(o *gateway.Operation) { o.Inspected = false },
		"scheme ws":     func(o *gateway.Operation) { o.Scheme = "ws" },
		"no method":     func(o *gateway.Operation) { o.Method = "" },
	}
	for name, change := range cases {
		op := upgradeOp()
		change(&op)
		if v, err := d.Decide(t.Context(), op, true); !errors.Is(err, egress.ErrUnsupported) {
			t.Errorf("%s: %+v, %v", name, v, err)
		}
	}
}

func TestWebSocketAsAdvice(t *testing.T) {
	t.Parallel()
	r := allow("a", "")
	r.Result.Advice = []policy.Obligation{webSocketAllow()}
	_, err := egress.Compile(t.Context(), policy.Set{Layers: []policy.Layer{grant(pol("p", r))}})
	if !errors.Is(err, egress.ErrInvalidRules) {
		t.Errorf("got %v", err)
	}
}

// The approval spent by a GET keeps no upgrade of the same flow.
func TestApprovedRequestKeepsNoUpgrade(t *testing.T) {
	t.Parallel()
	m := manager(t)
	d := decider(t, compile(t, grant(pol("api",
		rule("w", toHost, policy.EffectRequireApproval, approvers("maintainers"), webSocketAllow())))),
		egress.WithApprovals(m))
	op := requestOp("GET", "/ws")
	approve(t, m, decide(t, d, op, true).Details[egress.DetailApprovalID], "maria")
	if !decide(t, d, op, true).Allow {
		t.Fatal("not spent")
	}
	if v := decide(t, d, upgradeOp(), false); v.Allow {
		t.Errorf("got %+v", v)
	}
}

// A rule that reads the time can change what is asked while the revision stays,
// and the strategy of the later requirement then decides.
func TestLaterInvalidationStrategyCounts(t *testing.T) {
	t.Parallel()
	tick := clock.NewFake(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
	m, err := approval.New(approval.NewMemoryStore(), members, approval.WithClock(tick))
	if err != nil {
		t.Fatal(err)
	}
	const request = "action == \"http.request\""
	set := compile(t, grant(
		pol("a", rule("r", request, policy.EffectRequireApproval,
			approvers("maintainers", "invalidation", "invalidate_on_any_change"))),
		pol("b",
			allow("early", request+" && now < date(\"2030-01-01T00:10:00Z\")",
				approvers("maintainers", "invalidation", "invalidate_on_material_change")),
			allow("late", request+" && now >= date(\"2030-01-01T00:10:00Z\")",
				obligation(egress.ObligationAudit, nil))),
	))
	d, err := egress.New(serve(set), serve(emergency(t)), egress.WithApprovals(m), egress.WithClock(tick))
	if err != nil {
		t.Fatal(err)
	}
	op := requestOp("POST", "/")
	approve(t, m, decide(t, d, op, true).Details[egress.DetailApprovalID], "maria")
	if !decide(t, d, op, true).Allow {
		t.Fatal("not spent")
	}
	// Within the time a flow is remembered without a decision.
	for range 11 {
		tick.Advance(time.Minute)
		decide(t, d, op, false)
	}
	if v := decide(t, d, op, false); v.Allow {
		t.Errorf("kept: %+v", v)
	}
}

func TestWebSocketBesideABodyLimitWarns(t *testing.T) {
	t.Parallel()
	rules := socketRules(t, obligation(egress.ObligationBodyLimit, map[string]any{"max": 1}))
	want := []string{`layer "grants", policy "api", rule "ws": websocket.allow never allows an upgrade beside limit.body`}
	if got := rules.Warnings(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}
