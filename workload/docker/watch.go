package docker

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// maxRestarts is how often a relay that lost its interface is started again
// while a workload is watched.
const maxRestarts = 3

// foreignStart is why a workload breaks that runs, or has run, without Start.
const foreignStart = "the workload was started by somebody else"

// eventFilter is what the watch asks the engine for.
const eventFilter = `{"type":["network","container"],"event":["connect","disconnect","die","destroy","pause"]}`

// events reads the stream into a channel and closes it when the stream ends.
func events(ctx context.Context, r io.Reader, out chan<- event) {
	defer close(out)
	// The bound is per event: it is set again after each.
	limited := &io.LimitedReader{R: r, N: maxEvent}
	d := json.NewDecoder(limited)
	for {
		var ev event
		if err := d.Decode(&ev); err != nil {
			return
		}
		limited.N = maxEvent
		select {
		case out <- ev:
		case <-ctx.Done():
			return
		}
	}
}

// watch follows the events of the engine and reads the objects back from time
// to time, until the instance is closed.
func (in *instance) watch() (err error) {
	in.with(func(ctx context.Context) {
		res, serr := in.p.api.send(ctx, http.MethodGet, "/events", url.Values{"filters": {eventFilter}}, nil, "")
		if serr != nil {
			err = fmt.Errorf("docker: watch the engine: %w", serr)
			return
		}
		stream := make(chan event, 64)
		in.work(func(ctx context.Context) {
			defer func() { _ = res.Body.Close() }()
			events(ctx, res.Body, stream)
		})
		in.work(func(ctx context.Context) { in.supervise(ctx, stream) })
	})
	return err
}

// supervise handles events and periodic checks, one at a time.
func (in *instance) supervise(ctx context.Context, stream <-chan event) {
	restarts, lost := 0, ""
	timer := in.p.clock.After(in.p.interval)
	for !in.finished() {
		var why string
		select {
		case <-ctx.Done():
			return
		case <-in.done:
			return
		case ev, ok := <-stream:
			if !ok {
				stream, lost = nil, "the event stream of the engine ended"
				if ctx.Err() == nil {
					in.p.forget()
				}
				why = lost
				break
			}
			why = in.judgeEvent(ctx, ev, &restarts)
		case <-timer:
			why = cmp.Or(lost, in.recheck(ctx, &restarts))
			timer = in.p.clock.After(in.p.interval)
		}
		// A break is not taken while a Close removes the objects; if that
		// fails, the next check finds it again.
		if why != "" && in.breakWith(why) {
			return
		}
	}
}

// judgeEvent returns why an event breaks the isolation, or nothing.
func (in *instance) judgeEvent(ctx context.Context, ev event, restarts *int) string {
	s := in.box
	switch s.mode {
	case noNetwork:
		return judgeNoNetwork(s, ev)
	case viaSocket:
		return in.judgeSocketRelay(ctx, ev, restarts)
	case viaRelay:
	}
	switch ev.Type {
	case "network":
		network, container := ev.Actor.ID, ev.Actor.Attributes["container"]
		ours := container == s.holderID || container == s.relayID || container == s.workloadID
		switch {
		case ev.Action == "connect" && network == s.networkID && container != s.holderID && container != s.relayID:
			return "another container was attached to the workload's network"
		case ev.Action == "connect" && (container == s.holderID || container == s.workloadID) && network != s.networkID,
			ev.Action == "connect" && container == s.relayID && network != s.networkID && network != in.pf.uplinkID:
			return "a second network was attached"
		case ev.Action == "disconnect" && container == s.holderID:
			return "the holder lost its network"
		case ev.Action == "disconnect" && ours && container == s.relayID:
			return in.checkRelay(ctx, restarts)
		}
	case "container":
		switch ev.Actor.ID {
		case s.holderID:
			return "the holder ended or was changed"
		case s.relayID:
			return in.checkRelay(ctx, restarts)
		case s.workloadID:
			if ev.Action == "pause" {
				return ""
			}
		}
	}
	return ""
}

// judgeNoNetwork returns why an event breaks a workload without a network.
// Nothing connects or disconnects such a holder but somebody else, and a
// network that was attached and detached again leaves no other trace.
func judgeNoNetwork(s *sandbox, ev event) string {
	switch ev.Type {
	case "network":
		if c := ev.Actor.Attributes["container"]; c == s.holderID || c == s.workloadID {
			return "the network of a workload without one was changed"
		}
	case "container":
		if ev.Actor.ID == s.holderID {
			return "the holder ended or was changed"
		}
	}
	return ""
}

// judgeSocketRelay returns why an event breaks a workload of
// [WithSocketRelay]. Its namespace is that of a workload without a network; the
// relay and the pipe are its only way out.
func (in *instance) judgeSocketRelay(ctx context.Context, ev event, restarts *int) string {
	s := in.box
	switch ev.Type {
	case "network":
		switch ev.Actor.Attributes["container"] {
		case s.holderID, s.workloadID, s.relayID:
			return "the network of a workload without one was changed"
		case s.pipeID:
			if ev.Action != "connect" || ev.Actor.ID != in.pf.uplinkID {
				return "the network of the pipe was changed"
			}
		}
	case "container":
		switch ev.Actor.ID {
		case s.holderID:
			return "the holder ended or was changed"
		case s.pipeID:
			return "the pipe ended or was changed"
		case s.relayID:
			return in.checkRelay(ctx, restarts)
		}
	}
	return ""
}

// checkRelay looks at the relay after an event about it. A relay that lost its
// interface is started again; the events of the engine that took it away have
// their own judgement.
func (in *instance) checkRelay(ctx context.Context, restarts *int) string {
	c, err := in.p.inspect(ctx, in.box.relayID)
	switch {
	case err != nil:
		return "the relay cannot be inspected"
	case c.State.Running:
		return ""
	case c.State.ExitCode != bootstrap.ExitInterfaceLost || *restarts >= maxRestarts:
		return "the relay ended"
	}
	*restarts++
	in.p.log.Warn("docker: the relay lost its interface and is started again", "workload", in.key.id)
	if err := in.p.startContainer(ctx, in.box.relayID); err != nil {
		return "the relay cannot be started again"
	}
	return in.recheck(ctx, restarts)
}

// recheck reads everything back. What cannot be read back cannot be confirmed.
func (in *instance) recheck(ctx context.Context, restarts *int) string {
	e, err := in.p.current(ctx)
	if err != nil {
		return "the engine cannot be asked"
	}
	if e.identity() != in.pf.engine.identity() {
		return "the engine changed"
	}
	relayed := in.box.mode != noNetwork
	if relayed {
		c, err := in.p.inspect(ctx, in.box.relayID)
		if err != nil {
			return "the relay cannot be inspected"
		}
		if !c.State.Running && c.State.ExitCode == bootstrap.ExitInterfaceLost && *restarts < maxRestarts {
			return in.checkRelay(ctx, restarts)
		}
	}
	// Start reads back itself that the workload has not run.
	v, _, err := in.p.readBack(ctx, in.box, running)
	if err != nil {
		return "the workload's objects cannot be read back"
	}
	// Start notes that it is about to start before it asks the engine, so the
	// note is read again after the workload was inspected.
	if !in.wasAsked() {
		work, err := in.p.inspect(ctx, in.box.workloadID)
		if err != nil {
			return "the workload cannot be inspected"
		}
		v.add(work.State.Status == "created" || in.wasAsked(), isolation.VerifiedFirst, foreignStart)
	}
	if len(v) > 0 {
		// The relay may have lost its interface while it was read back.
		if relayed {
			c, err := in.p.inspect(ctx, in.box.relayID)
			if err == nil && !c.State.Running && c.State.ExitCode == bootstrap.ExitInterfaceLost && *restarts < maxRestarts {
				return in.checkRelay(ctx, restarts)
			}
		}
		reasons := make([]string, len(v))
		for i := range v {
			reasons[i] = v[i].Reason
		}
		slices.Sort(reasons)
		return reasons[0]
	}
	return ""
}

func (in *instance) wasAsked() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.asked
}
