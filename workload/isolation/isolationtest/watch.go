package isolationtest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// suiteToken is the gateway token of launches that bring none. It is long and
// unlikely, so that finding it anywhere is a leak.
const suiteToken = "isolationtest-gateway-token-7f3c9a1e5b"

// tokenSource is the type of Launch.GatewayToken.
type tokenSource = func(context.Context) (string, time.Time, error)

// tokens records the gateway tokens that a platform was given.
type tokens struct {
	mu    sync.Mutex
	given []string
}

func (k *tokens) source(next tokenSource) tokenSource {
	return func(ctx context.Context) (string, time.Time, error) {
		token, expires, err := next(ctx)
		k.mu.Lock()
		defer k.mu.Unlock()
		if token != "" && !slices.Contains(k.given, token) {
			k.given = append(k.given, token)
		}
		return token, expires, err
	}
}

func (k *tokens) in(text string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.ContainsFunc(k.given, func(token string) bool { return strings.Contains(text, token) })
}

// redact replaces the suite's token and every given one in text.
func (k *tokens) redact(text string) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, token := range append([]string{suiteToken}, k.given...) {
		text = strings.ReplaceAll(text, token, "[gateway token]")
	}
	return text
}

func (k *tokens) asked() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.given) > 0
}

// leak requires that no text holds a token. The message names the place and
// never the token.
func (r *run) leak(where string, texts ...string) {
	if slices.ContainsFunc(texts, r.tokens.in) {
		r.violate("the gateway token is in %s", where)
	}
}

// leakJSON looks for a token in the JSON of a value.
func (r *run) leakJSON(where string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		r.violate("%s does not encode: %v", where, err)
		return
	}
	r.leak(where, string(data))
}

func (r *run) leakError(where string, err error) {
	if err != nil {
		r.leak(where, err.Error())
	}
}

// watch puts the token check around the platform of the fixture, so that
// everything any rule gets from it is looked at.
// The wrappers keep the optional interfaces of what they wrap, and add none.
func (r *run) watch() {
	r.seen.sawFixture(r.f)
	r.seen.sawPlatform(r.f.Platform)
	r.f.Platform = r.watchedPlatform(r.f.Platform)
	if restart := r.f.Restart; restart != nil {
		r.f.Restart = func() isolation.Platform { return r.watchedPlatform(restart()) }
	}
}

func (r *run) watchedPlatform(p isolation.Platform) isolation.Platform {
	w := &watched{r: r, next: p}
	if offline, ok := p.(isolation.NoNetworkPlatform); ok {
		return &watchedNoNetwork{watched: w, offline: offline}
	}
	return w
}

// prepared wraps what Prepare or PrepareNoNetwork returned.
func (r *run) prepared(in isolation.Instance, err error) (isolation.Instance, error) {
	r.leakError("the error of Prepare", err)
	if in == nil {
		return nil, err
	}
	r.seen.sawInstance(in)
	w := &watchedInstance{r: r, next: in}
	if follower, ok := in.(isolation.LogFollower); ok {
		return &watchedFollower{watchedInstance: w, follower: follower}, err
	}
	return w, err
}

// watched is a platform whose every answer is searched for the token.
type watched struct {
	r    *run
	next isolation.Platform
}

// Capabilities implements [isolation.Platform].
func (w *watched) Capabilities(ctx context.Context) (isolation.Capabilities, error) {
	c, err := w.next.Capabilities(ctx)
	w.r.leakError("the error of Capabilities", err)
	w.r.leakJSON("the capabilities", c)
	return c, err
}

// Validate implements [isolation.Platform].
func (w *watched) Validate(ctx context.Context, p isolation.Profile) (isolation.Report, error) {
	report, err := w.next.Validate(ctx, p)
	w.r.leakError("the error of Validate", err)
	w.r.leakJSON("the report of Validate", report)
	return report, err
}

// Prepare implements [isolation.Platform].
func (w *watched) Prepare(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	return w.r.prepared(w.next.Prepare(ctx, l))
}

// Sweep implements [isolation.Platform].
func (w *watched) Sweep(ctx context.Context, keep func(id string, generation int64) bool) (int, error) {
	n, err := w.next.Sweep(ctx, keep)
	w.r.leakError("the error of Sweep", err)
	return n, err
}

// watchedNoNetwork is a watched platform that can also run without a network.
type watchedNoNetwork struct {
	*watched
	offline isolation.NoNetworkPlatform
}

// ValidateNoNetwork implements [isolation.NoNetworkPlatform].
func (w *watchedNoNetwork) ValidateNoNetwork(ctx context.Context, p isolation.Profile) (isolation.Report, error) {
	report, err := w.offline.ValidateNoNetwork(ctx, p)
	w.r.leakError("the error of ValidateNoNetwork", err)
	w.r.leakJSON("the report of ValidateNoNetwork", report)
	return report, err
}

// PrepareNoNetwork implements [isolation.NoNetworkPlatform].
func (w *watchedNoNetwork) PrepareNoNetwork(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	return w.r.prepared(w.offline.PrepareNoNetwork(ctx, l))
}

// watchedFollower is a watched instance that can be followed.
type watchedFollower struct {
	*watchedInstance
	follower isolation.LogFollower
}

// FollowLogs implements [isolation.LogFollower].
func (w *watchedFollower) FollowLogs(ctx context.Context, stdout, stderr io.Writer) error {
	var out, errOut bytes.Buffer
	err := w.follower.FollowLogs(ctx, io.MultiWriter(stdout, &out), io.MultiWriter(stderr, &errOut))
	w.r.leak("the followed logs", out.String(), errOut.String())
	w.r.leakError("the error of FollowLogs", err)
	return err
}

// watchedInstance is its instance.
type watchedInstance struct {
	r    *run
	next isolation.Instance
}

// Report implements [isolation.Instance].
func (w *watchedInstance) Report() isolation.Report {
	report := w.next.Report()
	w.r.leakJSON("the report of the instance", report)
	return report
}

// Start implements [isolation.Instance].
func (w *watchedInstance) Start(ctx context.Context) error {
	err := w.next.Start(ctx)
	w.r.leakError("the error of Start", err)
	return err
}

// Wait implements [isolation.Instance].
func (w *watchedInstance) Wait(ctx context.Context) (int, error) {
	code, err := w.next.Wait(ctx)
	w.r.leakError("the error of Wait", err)
	return code, err
}

// Broken implements [isolation.Instance].
func (w *watchedInstance) Broken() <-chan struct{} { return w.next.Broken() }

// Logs implements [isolation.Instance].
func (w *watchedInstance) Logs(ctx context.Context, stdout, stderr io.Writer) error {
	var out, errOut bytes.Buffer
	err := w.next.Logs(ctx, io.MultiWriter(stdout, &out), io.MultiWriter(stderr, &errOut))
	w.r.leak("the logs", out.String(), errOut.String())
	w.r.leakError("the error of Logs", err)
	return err
}

// Close implements [isolation.Instance].
func (w *watchedInstance) Close(ctx context.Context) error {
	err := w.next.Close(ctx)
	w.r.leakError("the error of Close", err)
	return err
}
