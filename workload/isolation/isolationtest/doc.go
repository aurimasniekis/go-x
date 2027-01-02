// Package isolationtest tests an [isolation.Platform] against its contract, and
// has a fake platform.
//
// [Run] runs every [Rule] against a platform. The platform's tests describe it
// in a [Fixture]: the platform, a launch that works, and hooks that let the
// suite see what the platform holds and make things go wrong.
//
//	func TestConformance(t *testing.T) {
//		isolationtest.Run(t, func(t *testing.T) isolationtest.Fixture {
//			p := newPlatform(t)
//			return isolationtest.Fixture{
//				Platform: p,
//				Launch:   isolation.Launch{ID: "conformance", Generation: 1, Image: image},
//				Objects:  objects(p),
//				// ... the other hooks
//			}
//		})
//	}
//
// # Not verified
//
// A missing hook or prerequisite is not a pass. The rule that needs it is
// reported as not verified and its test is skipped. Every rule logs one line
// that a build can count, in the output of "go test -v" and "go test -json":
//
//	isolation-conformance: rule=sweep status=verified
//	isolation-conformance: rule=broken status=not_verified reason="no Breaks"
//	isolation-conformance: rule=close status=failed reason="..."
//
// A build that requires a platform to be verified fails on any status but
// verified, and also when a rule of [Rules] has no line at all, leaving out the
// rules of optional interfaces that the platform is not meant to have.
//
// # Optional interfaces
//
// [RulePorts], [RuleNoNetwork] and [RuleNoNetworkBroken] are for an
// [isolation.NoNetworkPlatform], and [RuleFollowLogs] is for instances that are
// an [isolation.LogFollower]. Without the interface a rule is not run: its line
// says not_verified, [Run] makes no subtest for it and [Check] returns no
// result, so that a platform from before the interface still passes. A build
// that requires one of these rules requires its result or its "verified" line.
// A fixture with a hook of an interface says that the platform means to have
// it; without the interface its rules then run and fail.
//
// # The gateway token
//
// In every rule, everything the platform returns is searched for the gateway
// token: errors, reports, capabilities, logs, object names and what
// [Fixture.Visible] returns. A message never quotes it.
//
// # What it cannot show
//
// The suite sees a platform only through the Platform interface and the hooks.
// It cannot show that the isolation itself holds: that is what the platform's
// probes and its own tests against a real system are for. It also does not
// see a probe run: [RuleProbes] reads what a report names. It does not
// crash a Validate, so that Sweep removes the remains of one is for the
// platform's own tests. It finds the token only as it is, not encoded, hashed
// or split, and only where a method or a hook shows it; it does not check that
// the token is renewed.
//
// # Fake
//
// [NewFake] is a Platform that keeps everything in memory. It runs no process
// and isolates nothing; it is for testing code that uses a Platform. It has both
// optional interfaces, and [Fake.Basic] returns it without them.
package isolationtest
