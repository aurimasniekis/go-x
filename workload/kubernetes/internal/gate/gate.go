// Package gate is what the helper binary of the module does inside a Pod: the
// start gate, the control probe, the neighbor that the gate must not reach
// and the assembly of the injected files.
package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

// Input is what the gate is told to check. The platform writes it into an
// annotation of the Pod, which the gate reads as a file and reads again before
// every round.
type Input struct {
	Required   []probe.Target `json:"required"`
	Prohibited []probe.Target `json:"prohibited"`
	// Control is what the prohibited targets gave from a Pod without the
	// policy.
	Control []probe.Observation `json:"control,omitempty"`
	// Must names the prohibited targets that are enforced or the round is not
	// clean. The others must only not be reached.
	Must []string `json:"must,omitempty"`
	// Ignore names the targets whose guarantee the caller has waived.
	Ignore []string `json:"ignore,omitempty"`
	// Accept names the targets of Ignore that may also be reached.
	Accept []string `json:"accept,omitempty"`
	// UID is the UID of the Pod that Release and Go are meant for.
	UID string `json:"uid,omitempty"`
	// Release, once set, starts the rounds that count for the start: after
	// clean ones the gate says [Clean].
	Release string `json:"release,omitempty"`
	// Go, once equal to Release, lets the gate end after one more clean round.
	Go            string `json:"go,omitempty"`
	TimeoutMillis int    `json:"timeout_ms"`
	// Write counts the times the input was written again without another
	// change. The gate ignores it: a changed annotation is what makes the
	// kubelet write the file once more.
	Write int `json:"write,omitempty"`
}

// The events that the gate prints, one JSON object per line.
const (
	Ready  = "ready"  // clean rounds; waiting for the release
	Clean  = "clean"  // clean rounds after the release; waiting for the go
	Passed = "passed" // released and clean: the gate ends with success
	Failed = "failed" // the gate ends with an error
)

// Event is a line of the gate.
type Event struct {
	Event   string        `json:"event"`
	Release string        `json:"release,omitempty"`
	Reasons []string      `json:"reasons,omitempty"`
	Output  *probe.Output `json:"output,omitempty"`
	// Reached names the prohibited targets that any round so far reached, also
	// one before the clean rounds.
	Reached []string `json:"reached,omitempty"`
}

// Config is how the gate runs.
type Config struct {
	Rounds   int           // clean rounds in a row
	Deadline time.Duration // to get them, from the start and from the release
	Interval time.Duration // between rounds
	UID      string        // of the Pod the gate runs in
	// Read returns the current input, or ok false when there is none yet.
	Read func() (Input, bool, error)
	// Probe runs one round.
	Probe func(ctx context.Context, in probe.Input) (probe.Output, error)
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
	Out   io.Writer
	// Interfaces returns the names of the network interfaces of the Pod that
	// are up, without the loopback; nil skips the check. A Pod has one: a
	// second one is a way out that no policy covers.
	Interfaces func() ([]string, error)
}

// ErrRefused means that the gate did not pass.
var ErrRefused = errors.New("gate: the isolation is not shown")

// Judge says why a round is not clean; nothing means that it is. reached
// reports that a prohibited target was reached.
func Judge(in Input, out probe.Output) (reasons []string, reached bool) {
	results := map[string]bool{}
	for i := range out.Results {
		r := &out.Results[i]
		results[r.Target.Name] = true
		if slices.Contains(in.Ignore, r.Target.Name) {
			// Not having been shown is waived; having been reached is not.
			if !r.Required && r.Outcome == probe.Reached && !slices.Contains(in.Accept, r.Target.Name) {
				reached = true
				reasons = append(reasons, r.Target.Name+": reached a prohibited target")
			}
			continue
		}
		switch {
		case r.Required:
			if r.Level != isolation.Enforced {
				reasons = append(reasons, r.Target.Name+": "+r.Reason)
			}
		case r.Outcome == probe.Reached:
			reached = true
			reasons = append(reasons, r.Target.Name+": reached a prohibited target")
		case slices.Contains(in.Must, r.Target.Name) && r.Level != isolation.Enforced:
			reasons = append(reasons, r.Target.Name+": "+r.Reason)
		}
	}
	// Every target is judged: one without a result is not clean.
	for _, list := range [][]probe.Target{in.Required, in.Prohibited} {
		for i := range list {
			if !results[list[i].Name] {
				reasons = append(reasons, list[i].Name+": no result")
			}
		}
	}
	if len(in.Required) == 0 {
		reasons = append(reasons, "no required target")
	}
	return reasons, reached
}

type gating struct {
	c        Config
	clean    int
	said     string // the last of Ready and Clean that was printed for release
	release  string
	deadline time.Time
	reasons  []string
	last     *probe.Output
	reached  []string
}

func (r *gating) emit(event string) error {
	e := Event{Event: event, Release: r.release, Output: r.last, Reached: r.reached}
	if event == Failed {
		e.Reasons = r.reasons
	}
	if err := json.NewEncoder(r.c.Out).Encode(e); err != nil {
		return fmt.Errorf("gate: write: %w", err)
	}
	return nil
}

func (r *gating) fail(cause error) error {
	if cause != nil {
		r.reasons = []string{cause.Error()}
	}
	return errors.Join(ErrRefused, cause, r.emit(Failed))
}

// round runs one round and reports whether the gate is done.
func (r *gating) round(ctx context.Context, in Input) (done bool, err error) {
	// A release or go of another Pod is worth nothing.
	release, goes := "", false
	if in.Release != "" && in.UID == r.c.UID {
		release = in.Release
		goes = in.Go == release
	}
	// A file that is older than what was seen only delays.
	if release != r.release && release != "" {
		// What was seen before the release does not count.
		r.release, r.clean, r.said = release, 0, ""
		r.deadline = r.c.Now().Add(r.c.Deadline)
	}
	out, err := r.c.Probe(ctx, probe.Input{
		Required: in.Required, Prohibited: in.Prohibited, Control: in.Control, TimeoutMillis: in.TimeoutMillis,
	})
	if err != nil {
		return false, r.fail(err)
	}
	r.last = &out
	reasons, reached := Judge(in, out)
	for i := range out.Results {
		res := &out.Results[i]
		if !res.Required && res.Outcome == probe.Reached && !slices.Contains(in.Accept, res.Target.Name) &&
			!slices.Contains(r.reached, res.Target.Name) {
			r.reached = append(r.reached, res.Target.Name)
		}
	}
	if r.c.Interfaces != nil {
		names, err := r.c.Interfaces()
		switch {
		case err != nil:
			reasons = append(reasons, "the network interfaces cannot be read: "+err.Error())
		case len(names) > 1:
			reached = true
			reasons = append(reasons, "the Pod has more than one network interface: "+strings.Join(names, ", "))
		}
	}
	r.reasons = reasons
	if len(reasons) == 0 {
		r.clean++
	} else {
		r.clean = 0
	}
	switch {
	case r.said == Clean && goes && len(reasons) == 0:
		return true, r.emit(Passed)
	case r.clean >= r.c.Rounds && r.release != "" && r.said != Clean:
		r.said = Clean
		return false, r.emit(Clean)
	case r.clean >= r.c.Rounds && r.release == "" && r.said == "":
		r.said = Ready
		return false, r.emit(Ready)
	case r.said != "" && reached:
		return false, r.fail(nil)
	}
	return false, nil
}

// Run is the start gate. It returns nil only after Rounds clean rounds in a
// row that followed the release, and one more after the go; [ErrRefused] when
// it does not get there in time, or when a prohibited target is reached while
// it waits.
func Run(ctx context.Context, c Config) error {
	// The input needs the Pods that the targets name, which may take long to
	// start: its time is its own, and the rounds get theirs from the first one.
	r := &gating{c: c, reasons: []string{"no input"}, deadline: c.Now().Add(2 * c.Deadline)}
	told := false
	for {
		in, ok, err := c.Read()
		if err != nil {
			return r.fail(err)
		}
		if ok {
			if !told {
				told, r.deadline = true, c.Now().Add(c.Deadline)
			}
			if done, err := r.round(ctx, in); done || err != nil {
				return err
			}
		}
		if r.said == "" && !c.Now().Before(r.deadline) {
			return r.fail(nil)
		}
		if err := c.Sleep(ctx, c.Interval); err != nil {
			return fmt.Errorf("gate: %w", err)
		}
	}
}
