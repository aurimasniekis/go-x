package gateway_test

import (
	"context"
	"net/http"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// heldAttach is Credentials that waits until its flow's context ends.
type heldAttach struct {
	entered, ended, release chan struct{}
}

func (a heldAttach) Attach(ctx context.Context, _, _ string, _ *http.Request) (func(int), error) {
	close(a.entered)
	<-ctx.Done()
	close(a.ended)
	<-a.release
	return nil, context.Cause(ctx)
}

// The first to end a flow names its end: a client that left before the cut, or
// the cut, also when it is the application's code that gives up on it.
func TestWhoEndedTheFlowFirst(t *testing.T) {
	t.Parallel()
	for _, protocol := range []string{"http1", "http2"} {
		for _, want := range []string{"client_gone", "cut"} {
			t.Run(protocol+" "+want, func(t *testing.T) {
				t.Parallel()
				a := heldAttach{make(chan struct{}), make(chan struct{}), make(chan struct{})}
				e := newEnv(t, gateway.WithCredentials(a))
				e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
					return gateway.Verdict{Allow: true, Credential: "c"}, nil
				})
				url := e.server.PlainURL("/x")
				if protocol == "http2" {
					url = e.server.URL("/x")
				}
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				client, done := e.client("alice"), make(chan struct{})
				go func() {
					defer close(done)
					_, _ = status(ctx, client, url)
				}()
				<-a.entered
				cutAll := func() { e.gateway.CutWhere(func(gateway.Flow) bool { return true }) }
				if want == "cut" {
					cutAll()
					<-a.ended
				} else {
					leave()
					<-a.ended
					cutAll() // too late to name the end of the request
				}
				close(a.release)
				<-done
				if s := e.ended(gateway.ProtocolHTTP); s.Code != want {
					t.Errorf("ended with %q, want %q", s.Code, want)
				}
			})
		}
	}
}
