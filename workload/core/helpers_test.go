package workload_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"math/big"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/pki/trust"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
	workload "github.com/aurimasniekis/go-x/workload/core"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
)

const testToken = "lease-token-that-nobody-may-see"

// newRoot returns a bundle with one new CA certificate.
func newRoot(tb testing.TB, name string) trust.Bundle {
	tb.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		tb.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		tb.Fatal(err)
	}
	b, err := trust.New(cert)
	if err != nil {
		tb.Fatal(err)
	}
	return b
}

// events is a list that several goroutines write.
type events struct {
	mu   sync.Mutex
	list []string
}

func (e *events) add(s string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, s)
}

func (e *events) all() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.list)
}

func (e *events) count(s string) int {
	n := 0
	for _, v := range e.all() {
		if v == s {
			n++
		}
	}
	return n
}

// access is an Access that records what it did. Its hooks may be nil.
type access struct {
	events *events
	grant  workload.Grant
	// before runs before a grant is returned; its error is returned with
	// what was granted by then.
	before func() error
	mu     sync.Mutex                      // guards what follows
	revoke func(ctx context.Context) error // what revoking does
	starts []workload.Start
}

func (a *access) onRevoke(f func(ctx context.Context) error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.revoke = f
}

// policies are the names that access knows.
var policies = []string{"registry", "source"}

func (a *access) Grant(_ context.Context, s workload.Start) (workload.Grant, error) {
	a.mu.Lock()
	a.starts = append(a.starts, s)
	a.mu.Unlock()
	for _, p := range s.Spec.Policies {
		if !slices.Contains(policies, p) {
			return workload.Grant{}, fmt.Errorf("%w: %q", workload.ErrUnknownPolicy, p)
		}
	}
	g := a.grant
	g.Revoke = func(ctx context.Context) error {
		a.events.add("revoke")
		a.mu.Lock()
		revoke := a.revoke
		a.mu.Unlock()
		if revoke != nil {
			return revoke(ctx)
		}
		return nil
	}
	if a.before != nil {
		if err := a.before(); err != nil {
			return g, err
		}
	}
	return g, nil
}

// platform is the fake platform, with hooks around its steps. Set the hooks
// before it is used.
type platform struct {
	*isolationtest.Fake
	events *events

	validate func() error // before Validate
	prepared func() error // after Prepare
	started  func() error // after Start
	// degrade changes a report before it is checked.
	degrade func(*isolation.Report)
	// alter changes the report of an instance that the platform does not
	// check: a platform that breaks its contract.
	alter func(*isolation.Report)
	// misreport changes the report of a Validate after it passed.
	misreport func(*isolation.Report)
	// meddle gets each launch, and may change what it holds.
	meddle func(isolation.Launch)
	// wrap replaces what Prepare returns.
	wrap func(isolation.Instance) isolation.Instance
	// removed is the error of a Close of an instance, after it was removed.
	removed func() error
	// strictClose makes Close of an instance fail when its context has ended.
	strictClose bool

	mu       sync.Mutex
	launches []isolation.Launch
	profiles []isolation.Profile // of each Validate
	modes    []workload.NetworkMode

	starts atomic.Int32 // instances that were started
}

func (p *platform) check(report isolation.Report, profile isolation.Profile) (isolation.Report, error) {
	if p.degrade == nil {
		return report, nil
	}
	p.degrade(&report)
	return report, report.Check(profile)
}

func (p *platform) Validate(ctx context.Context, profile isolation.Profile) (isolation.Report, error) {
	return p.validated(ctx, workload.GatewayOnly, p.Fake.Validate, profile)
}

// ValidateNoNetwork and PrepareNoNetwork keep the hooks: without them the
// embedded Fake would be called past them.
func (p *platform) ValidateNoNetwork(ctx context.Context, profile isolation.Profile) (isolation.Report, error) {
	return p.validated(ctx, workload.NoNetwork, p.Fake.ValidateNoNetwork, profile)
}

func (p *platform) validated(ctx context.Context, mode workload.NetworkMode,
	validate func(context.Context, isolation.Profile) (isolation.Report, error), profile isolation.Profile,
) (isolation.Report, error) {
	p.mu.Lock()
	p.profiles = append(p.profiles, profile)
	p.modes = append(p.modes, mode)
	p.mu.Unlock()
	if p.validate != nil {
		if err := p.validate(); err != nil {
			return isolation.Report{}, err
		}
	}
	report, err := validate(ctx, profile)
	if err != nil {
		return report, err
	}
	report, err = p.check(report, profile)
	if err == nil && p.misreport != nil {
		p.misreport(&report)
	}
	return report, err
}

func (p *platform) Prepare(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	return p.prepare(ctx, p.Fake.Prepare, l)
}

func (p *platform) PrepareNoNetwork(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	return p.prepare(ctx, p.Fake.PrepareNoNetwork, l)
}

func (p *platform) prepare(ctx context.Context,
	prepare func(context.Context, isolation.Launch) (isolation.Instance, error), l isolation.Launch,
) (isolation.Instance, error) {
	p.mu.Lock()
	p.launches = append(p.launches, l)
	p.mu.Unlock()
	in, err := prepare(ctx, l)
	if err != nil {
		return nil, err
	}
	if _, err := p.check(in.Report(), l.Profile); err != nil {
		_ = in.Close(ctx)
		return nil, err
	}
	if p.prepared != nil {
		if err := p.prepared(); err != nil {
			// A platform that fails leaves nothing behind.
			_ = in.Close(ctx)
			return nil, err
		}
	}
	if p.meddle != nil {
		p.meddle(l)
	}
	if p.wrap != nil {
		return p.wrap(&instance{Instance: in, p: p}), nil
	}
	return &instance{Instance: in, p: p}, nil
}

func (p *platform) validatedModes() []workload.NetworkMode {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.modes)
}

func (p *platform) launch(tb testing.TB) isolation.Launch {
	tb.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.launches) != 1 {
		tb.Fatalf("%d launches, want 1", len(p.launches))
	}
	return p.launches[0]
}

func (p *platform) validations() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.profiles)
}

type instance struct {
	isolation.Instance
	p *platform
}

func (in *instance) Report() isolation.Report {
	report := in.Instance.Report()
	if in.p.alter != nil {
		in.p.alter(&report)
	}
	return report
}

func (in *instance) Start(ctx context.Context) error {
	if err := in.Instance.Start(ctx); err != nil {
		return err
	}
	in.p.starts.Add(1)
	if in.p.started != nil {
		if err := in.p.started(); err != nil {
			_ = in.Instance.Close(ctx)
			return err
		}
	}
	return nil
}

func (in *instance) Close(ctx context.Context) error {
	in.p.events.add("close")
	// A real platform cannot remove anything with an ended context.
	if err := ctx.Err(); err != nil && in.p.strictClose {
		return err
	}
	if err := in.Instance.Close(ctx); err != nil {
		return err
	}
	if in.p.removed != nil {
		return in.p.removed()
	}
	return nil
}

// binaries is a BinaryProvider of made-up binaries.
type binaries struct{ before func() error }

var helperContent = []byte("not really a program")

func (b *binaries) Resolve(_ context.Context, t bootstrap.Target) (bootstrap.Artifact, error) {
	if b.before != nil {
		if err := b.before(); err != nil {
			return bootstrap.Artifact{}, err
		}
	}
	return bootstrap.Artifact{
		Target: t, Size: int64(len(helperContent)), SHA256: sha256.Sum256(helperContent),
		Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(helperContent)), nil },
	}, nil
}

// env is a Runner with everything behind it.
type env struct {
	events   *events
	platform *platform
	binaries *binaries
	access   *access
}

func newEnv(tb testing.TB) *env {
	tb.Helper()
	e := &events{}
	return &env{
		events:   e,
		platform: &platform{Fake: isolationtest.NewFake(), events: e},
		binaries: &binaries{},
		access: &access{events: e, grant: workload.Grant{
			Token: testToken, Roots: newRoot(tb, "managed"), ProxyURL: "http://proxy.internal:3128",
		}},
	}
}

func (e *env) runner(tb testing.TB, opts ...workload.Option) *workload.Runner {
	tb.Helper()
	r, err := workload.New(e.platform, e.binaries, e.access, opts...)
	if err != nil {
		tb.Fatal(err)
	}
	return r
}

// objects fails the test when the platform holds anything.
func (e *env) nothingLeft(tb testing.TB) {
	tb.Helper()
	objects, err := e.platform.Objects(context.Background())
	if err != nil {
		tb.Fatal(err)
	}
	if len(objects) != 0 {
		tb.Errorf("left on the platform: %v", objects)
	}
}

func spec() workload.Spec { return workload.Spec{Image: isolationtest.FakeImage} }

// start starts s and closes the workload at the end of the test.
func start(tb testing.TB, r *workload.Runner, s workload.Spec) *workload.Workload {
	tb.Helper()
	w, err := r.Start(tb.Context(), s)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = w.Close(context.Background()) })
	return w
}

// content opens an injection of a launch.
func content(tb testing.TB, in isolation.Injection) []byte {
	tb.Helper()
	blob, err := in.Open(context.Background(), isolation.Target{OS: "linux", Arch: "amd64"})
	if err != nil {
		tb.Fatal(err)
	}
	var b bytes.Buffer
	if err := blob.Transfer(&b); err != nil {
		tb.Fatal(err)
	}
	return b.Bytes()
}

var errStep = errors.New("injected failure")
