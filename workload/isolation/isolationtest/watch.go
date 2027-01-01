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
func (r *run) watch() {
	r.f.Platform = &watched{r: r, next: r.f.Platform}
	if restart := r.f.Restart; restart != nil {
		r.f.Restart = func() isolation.Platform { return &watched{r: r, next: restart()} }
	}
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
	in, err := w.next.Prepare(ctx, l)
	w.r.leakError("the error of Prepare", err)
	if in == nil {
		return nil, err
	}
	return &watchedInstance{r: w.r, next: in}, err
}

// Sweep implements [isolation.Platform].
func (w *watched) Sweep(ctx context.Context, keep func(id string, generation int64) bool) (int, error) {
	n, err := w.next.Sweep(ctx, keep)
	w.r.leakError("the error of Sweep", err)
	return n, err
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
