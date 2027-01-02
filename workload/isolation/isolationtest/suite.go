package isolationtest

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// Fixture describes a platform to the suite. Platform and Launch are required;
// what else is missing makes the rules that need it not verified.
type Fixture struct {
	// Unavailable says why the platform cannot be tested here, such as "no
	// engine". Every rule is then not verified and nothing else is read.
	Unavailable string

	Platform isolation.Platform
	// Launch starts a workload that runs until it is stopped. The suite gives
	// it IDs of its own, made from Launch.ID, and adds injections.
	Launch isolation.Launch

	// Objects lists everything the platform holds for workloads and for
	// validations. What it keeps on purpose, such as a cached image, is left
	// out.
	Objects func(ctx context.Context) ([]Object, error)
	// Workload says what has happened to the process of a workload generation.
	// It answers for generations whose objects are gone, too.
	Workload func(ctx context.Context, id string, generation int64) (State, error)

	// Failures are the steps that can be made to fail.
	Failures []Failure
	// Changes happen to a prepared workload; each must make Start refuse.
	Changes []Change
	// Breaks happen to a running workload; each must close Broken. At least one
	// must be Unreachable, and at least one not.
	Breaks []Change

	// NoNetworkChanges happen to a workload without a network, such as a
	// network attached to it. Each is applied to a prepared workload, where it
	// must make Start refuse, and to a running one, where it must close Broken;
	// an Unreachable one only to a running one. At least one must not be
	// Unreachable. Only a platform that is an isolation.NoNetworkPlatform
	// needs them.
	NoNetworkChanges []Change

	// WayOut says whether anything built for a prepared or running workload
	// generation lets it reach over a network: true for one of Prepare, false
	// for one of PrepareNoNetwork. Read it from the system, not from what the
	// platform recorded. A container engine answers false for a container
	// that has no interface but the loopback, as with network mode "none". A
	// Pod has an interface either way: answer false when network policies
	// select the Pod for egress and none of them allows any. RuleNoNetwork
	// needs it; without it a platform that builds a network and sets
	// Report.NoNetwork from the request is not caught.
	WayOut func(ctx context.Context, l isolation.Launch) (bool, error)

	// Write makes the process of a running workload generation write stdout to
	// its standard output and stderr to its standard error, each a line that
	// ends in a newline. Exit makes that process end by itself, as when its
	// command is done. Both return once that is done. RuleFollowLogs needs
	// both, and RuleNoNetwork needs Exit.
	Write func(ctx context.Context, l isolation.Launch, stdout, stderr string) error
	Exit  func(ctx context.Context, l isolation.Launch) error
	// OneLog says that the platform keeps both streams in one log, so that
	// FollowLogs writes all of it to stdout.
	OneLog bool

	// Restart returns a Platform on the same system with none of the first
	// one's memory, as after a restart of the program.
	Restart func() isolation.Platform

	// Foreign is an image for another architecture than this process has.
	Foreign *Foreign

	// HostRoutesBack says that the host of the platform has a route back to
	// the workload, as a node has to its Pods. RuleProbes then takes a
	// probe.BoundConnect target together with an ordinary probe.UDP one for
	// isolation.NoHost in place of a probe.BoundUDP one: behind a gateway, or
	// a host that answers ARP for others, a BoundUDP target can never come
	// out enforced. Leave it false
	// where the host has no route back, as with an isolated bridge: a
	// BoundConnect target then misses the one-way path that BoundUDP sees.
	// The udp target is there because a policy can treat UDP differently; give
	// it a canary on the host that answers. The rule sees the kind alone, not
	// what answers it.
	HostRoutesBack bool

	// NeedsToken says that the platform needs Launch.GatewayToken, so the
	// suite expects Prepare to ask for it and to refuse without it. When
	// Launch has no GatewayToken the suite gives every launch a made-up one.
	NeedsToken bool
	// Visible returns everything that the process of a prepared or running
	// workload generation can see of what the platform made: environment,
	// command, labels and the content of files. The suite looks for the
	// gateway token in it.
	Visible func(ctx context.Context, id string, generation int64) ([]string, error)

	// Timeout bounds each call, on its own, and the wait for Broken; default
	// one minute.
	Timeout time.Duration
}

// Object is something a platform holds: a network, a container, a policy.
type Object struct {
	Name       string // unique among the objects of the platform
	ID         string // the workload, as its labels say; "" for a validation
	Generation int64  // as its labels say
}

// State is what happened to the process of a workload.
type State struct {
	Started bool // it was started at least once
	Running bool // it runs now
}

// Operation is a method that a [Failure] makes fail.
type Operation string

// The operations that a failure can belong to.
const (
	OpValidate Operation = "validate"
	OpPrepare  Operation = "prepare"
	OpStart    Operation = "start"
)

// Failure makes one step of an operation fail.
type Failure struct {
	Name      string
	Operation Operation
	// Inject makes the step fail from now on; restore ends that.
	Inject func() (restore func())
}

// Change alters the system behind a workload, as an administrator or a fault
// might.
type Change struct {
	Name  string
	Apply func(ctx context.Context, l isolation.Launch) error
	// Unreachable says, of a break, that the platform cannot reach the
	// workload after it, such as with its connection to the engine cut, so it
	// cannot confirm that the workload stopped. The hooks of the fixture must
	// still see the system.
	Unreachable bool
	// Restore undoes a break, so that the workload can be reached and removed
	// again. It is also called when Apply failed. nil: nothing to undo.
	Restore func(ctx context.Context, l isolation.Launch) error
}

// Foreign is an image for another architecture.
type Foreign struct {
	Image  string
	Target isolation.Target // what the image says it is for
}

// Rule is one part of the contract.
type Rule string

// The rules of the suite.
const (
	// RulePreflight: Capabilities creates nothing; Validate passes and removes
	// what it created; Prepare passes, and its report satisfies the profile. A
	// profile that excludes the platform's support state is refused.
	RulePreflight Rule = "preflight"
	// RuleWaivers: a waiver shows in the reports, and one without a reason
	// refuses and leaves nothing.
	RuleWaivers Rule = "waivers"
	// RuleFailedSteps: nothing is left after a failed step, a context that is
	// canceled before or during a call, an injection that cannot be opened or
	// one whose content does not match. A good injection is accepted.
	RuleFailedSteps Rule = "failed-steps"
	// RuleClose: Close leaves nothing and can be repeated, and it removes
	// everything also when its context has ended. Before that, a second Start
	// fails and changes nothing, Wait blocks while the workload runs and Logs
	// works.
	RuleClose Rule = "close"
	// RuleStartRefuses: Start refuses when a check changed, runs nothing and
	// leaves nothing.
	RuleStartRefuses Rule = "start-refuses"
	// RuleBroken: Broken closes when a guarantee stops holding, and Wait then
	// returns an error matching ErrBroken. A platform that can reach the
	// workload has stopped it by then. After an Unreachable break the error
	// also matches ErrStopUnconfirmed, and once the break is restored Sweep
	// removes what is left.
	RuleBroken Rule = "broken"
	// RuleGenerations: two generations of a workload share no object, and a
	// generation cannot be prepared twice.
	RuleGenerations Rule = "generations"
	// RuleSweep: Sweep removes what is left and spares what runs.
	RuleSweep Rule = "sweep"
	// RuleTarget: injections are opened for the platform of the image.
	RuleTarget Rule = "target"
	// RuleToken: the gateway token reaches nothing that the workload or a
	// reader of capabilities, reports, logs, errors and object names can see.
	// Every rule checks what the platform returns for it; this rule also makes
	// the platform fail, refuse and break.
	RuleToken Rule = "gateway-token"
	// RuleProbes: in the reports of Validate and Prepare, an Enforced
	// isolation.NoHost has a probe.BoundUDP target behind it (with
	// Fixture.HostRoutesBack, a probe.BoundConnect and a probe.UDP one will
	// do), and an Enforced
	// isolation.NoVsock a probe.VsockAny one, as Finding.Probes says. The suite
	// reads what the platform reports; it cannot see the probe run. The reports
	// of a workload without a network are read too.
	RuleProbes Rule = "probes"
	// RulePorts: a Launch.Ports that is empty and not nil is refused, by
	// Prepare and PrepareNoNetwork, and leaves nothing. It needs an
	// isolation.NoNetworkPlatform: platforms from before it take such a list
	// for the default ports.
	RulePorts Rule = "ports"
	// RuleNoNetwork: ValidateNoNetwork and PrepareNoNetwork report NoNetwork,
	// pass the profile and have no gateway finding; Validate and Prepare do
	// not report NoNetwork, and Fixture.WayOut agrees. A profile that
	// excludes the platform's support state is refused. Ports, DNS, a subnet
	// or a gateway token are each refused and leave nothing. What
	// RuleFailedSteps, RuleClose and RuleWaivers require of refusals and
	// cleanup holds for the two methods too, and a generation cannot be
	// prepared twice; a step of Fixture.Failures that PrepareNoNetwork does
	// not have may succeed, and one of OpPrepare must make it fail. A
	// workload that starts, ends and is closed or swept leaves nothing. It
	// needs an isolation.NoNetworkPlatform.
	RuleNoNetwork Rule = "no-network"
	// RuleNoNetworkBroken: each of Fixture.NoNetworkChanges makes Start refuse
	// for a prepared workload without a network and breaks a running one, as
	// RuleStartRefuses and RuleBroken require. It needs an
	// isolation.NoNetworkPlatform.
	RuleNoNetworkBroken Rule = "no-network-broken"
	// RuleFollowLogs: FollowLogs fails before Start; it writes the output so
	// far, the output that comes later and the last one before the end, each
	// once and to its own writer (all to stdout with Fixture.OneLog), also in
	// two calls at once; it returns nil when the workload has ended, and an
	// error when its context ends first. It needs instances that are an
	// isolation.LogFollower.
	RuleFollowLogs Rule = "follow-logs"
)

// Rules returns every rule, in the order the suite runs them.
func Rules() []Rule {
	return []Rule{
		RulePreflight, RuleWaivers, RuleFailedSteps, RuleClose, RuleStartRefuses,
		RuleBroken, RuleGenerations, RuleSweep, RuleTarget, RuleToken, RuleProbes,
		RulePorts, RuleNoNetwork, RuleNoNetworkBroken, RuleFollowLogs,
	}
}

// Status is the verdict on a rule.
type Status string

// The verdicts.
const (
	Verified    Status = "verified"
	Failed      Status = "failed"
	NotVerified Status = "not_verified"
)

// Marker begins the line that each rule logs.
const Marker = "isolation-conformance:"

// Result is the outcome of one rule.
type Result struct {
	Rule       Rule
	Violations []string // what the platform did against the contract
	Missing    []string // what kept the rule, or a part of it, from being checked
}

// Status is Failed with any violation, else NotVerified with anything missing,
// else Verified.
func (r Result) Status() Status {
	switch {
	case len(r.Violations) > 0:
		return Failed
	case len(r.Missing) > 0:
		return NotVerified
	default:
		return Verified
	}
}

// String is the line described in the package documentation.
func (r Result) String() string {
	s := Marker + " rule=" + string(r.Rule) + " status=" + string(r.Status())
	if reasons := slices.Concat(r.Violations, r.Missing); len(reasons) > 0 {
		s += " reason=" + strconv.Quote(strings.Join(reasons, "; "))
	}
	return s
}

// Run tests a platform against every rule, as one subtest each. newPlatform is
// called once per rule, with that subtest, and should register its own cleanup.
// It must not call t.Parallel: the rules of a platform run one after another.
// A subtest fails on a violation and is skipped when its rule is not verified.
//
// A rule for an optional interface that the platform does not have, as an
// earlier rule showed, gets no subtest: its line is logged on t, with
// not_verified. A fixture with a hook of that interface (NoNetworkChanges or
// WayOut; Write or OneLog, or Exit without either interface) says that the
// platform means to have it: the rule then runs and fails.
//
// newPlatform should set Fixture.Unavailable rather than skip the test itself;
// if it skips, the rule is still reported as not verified.
func Run(t *testing.T, newPlatform func(t *testing.T) Fixture) {
	t.Helper()
	seen := &support{}
	for _, rule := range Rules() {
		if why := seen.lacks(rule); why != "" {
			t.Log(Result{Rule: rule, Missing: []string{why}}.String())
			continue
		}
		t.Run(string(rule), func(t *testing.T) {
			res := evaluate(t, rule, newPlatform, seen)
			t.Log(res.String())
			for _, v := range res.Violations {
				t.Errorf("%s: %s", rule, v)
			}
			if res.Status() == NotVerified {
				t.Skip("not verified: " + strings.Join(res.Missing, "; "))
			}
		})
	}
}

// Check runs the same rules as [Run] and returns the results instead of failing
// t, for a caller that judges them itself. It logs the line of each rule.
//
// A rule for an optional interface that the platform does not have has no
// result; only its line, with not_verified, is logged, unless the fixture has
// hooks of that interface, as for [Run]. A caller that requires such a rule
// requires a result for it.
func Check(t *testing.T, newPlatform func(t *testing.T) Fixture) []Result {
	t.Helper()
	var results []Result
	seen := &support{}
	for _, rule := range Rules() {
		if why := seen.lacks(rule); why != "" {
			t.Log(Result{Rule: rule, Missing: []string{why}}.String())
			continue
		}
		t.Run(string(rule), func(t *testing.T) {
			res := evaluate(t, rule, newPlatform, seen)
			t.Log(res.String())
			results = append(results, res)
		})
		// A subtest that newPlatform skipped or ended has no result.
		if len(results) == 0 || results[len(results)-1].Rule != rule {
			results = append(results, Result{Rule: rule, Missing: []string{"the fixture ended the test"}})
		}
	}
	return results
}

// support is which optional interfaces the platform of one run of the suite
// has shown to have. Nothing is lacking before that.
type support struct {
	mu                  sync.Mutex
	platform, noNetwork bool // a platform was seen; it had no-network
	instance, follow    bool // an instance was seen; one could be followed
	// The fixture has hooks for the interface.
	meantNoNetwork, meantFollow bool
}

// meansNoNetwork reports whether the fixture has a hook that only a platform
// with workloads without a network needs.
func (f Fixture) meansNoNetwork() bool {
	return len(f.NoNetworkChanges) > 0 || f.WayOut != nil
}

// meansFollowing reports the same for instances that can be followed. Exit
// serves both interfaces.
func (f Fixture) meansFollowing(p isolation.Platform) bool {
	if f.Write != nil || f.OneLog {
		return true
	}
	_, offline := p.(isolation.NoNetworkPlatform)
	return f.Exit != nil && !offline
}

func (s *support) sawFixture(f Fixture) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.meantNoNetwork = s.meantNoNetwork || f.meansNoNetwork()
	s.meantFollow = s.meantFollow || f.meansFollowing(f.Platform)
}

func (s *support) sawPlatform(p isolation.Platform) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := p.(isolation.NoNetworkPlatform)
	s.platform, s.noNetwork = true, s.noNetwork || ok
}

func (s *support) sawInstance(in isolation.Instance) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := in.(isolation.LogFollower)
	s.instance, s.follow = true, s.follow || ok
}

const (
	noNetworkLacking = "the platform is no isolation.NoNetworkPlatform"
	followLacking    = "the instances of the platform are no isolation.LogFollower"
)

// lacks says why rule is not for this platform, or returns "".
func (s *support) lacks(rule Rule) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch rule {
	case RulePorts, RuleNoNetwork, RuleNoNetworkBroken:
		if s.platform && !s.noNetwork && !s.meantNoNetwork {
			return noNetworkLacking
		}
	case RuleFollowLogs:
		if s.instance && !s.follow && !s.meantFollow {
			return followLacking
		}
	case RulePreflight, RuleWaivers, RuleFailedSteps, RuleClose, RuleStartRefuses,
		RuleBroken, RuleGenerations, RuleSweep, RuleTarget, RuleToken, RuleProbes:
	}
	return ""
}

// evaluate runs one rule.
func evaluate(t *testing.T, rule Rule, newPlatform func(t *testing.T) Fixture, seen *support) (res Result) {
	t.Helper()
	res.Rule = rule
	done := false
	defer func() {
		if !done && t.Skipped() {
			t.Log(Result{Rule: rule, Missing: []string{"the fixture skipped the test"}}.String())
		}
	}()
	f := newPlatform(t)
	switch {
	case f.Unavailable != "":
		res.Missing = []string{f.Unavailable}
	case f.Platform == nil:
		res.Missing = []string{"no Platform"}
	default:
		if f.Timeout <= 0 {
			f.Timeout = time.Minute
		}
		r := &run{t: t, f: f, res: &res, tokens: &tokens{}, seen: seen}
		r.watch()
		r.check(rule)
		// A token may have been given after a message that quotes it.
		for _, messages := range [][]string{res.Violations, res.Missing} {
			for i := range messages {
				messages[i] = r.tokens.redact(messages[i])
			}
		}
	}
	done = true
	return res
}

// run is one rule being checked.
type run struct {
	t      *testing.T
	f      Fixture
	res    *Result
	tokens *tokens // the gateway tokens that the platform was given
	seen   *support

	mu sync.Mutex // guards res: the platform is watched from any goroutine
}

// violate records a violation. A message never holds a gateway token, also
// when it quotes an error or a name that does.
func (r *run) violate(format string, args ...any) {
	message := r.tokens.redact(fmt.Sprintf(format, args...))
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.res.Violations, message) {
		r.res.Violations = append(r.res.Violations, message)
	}
}

func (r *run) missing(what string) {
	what = r.tokens.redact(what)
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.res.Missing, what) {
		r.res.Missing = append(r.res.Missing, what)
	}
}
