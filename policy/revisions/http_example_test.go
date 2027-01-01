package revisions_test

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/aurimasniekis/go-x/policy/revisions"
)

// bearer adds a follower's token to its requests.
type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

// tokens identifies a caller by its token and lets it follow "rules" only.
func tokens(r *http.Request) (string, error) {
	const want = "Bearer example-token"
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) != 1 {
		return "", errors.New("unknown token")
	}
	if r.PathValue("name") != "rules" {
		return "", errors.New("not a name of this caller")
	}
	return "gateway-1", nil
}

// One process serves its documents; another follows one and reports what it
// serves.
func ExampleHandler() {
	ctx := context.Background()
	s, db := openStore(ctx)
	defer func() { _ = db.Close() }()
	if err := revisions.InstallFollowers(ctx, db); err != nil {
		panic(err)
	}
	server := httptest.NewServer(revisions.Handler(s, tokens))
	defer server.Close()

	_, _ = s.Append(ctx, revisions.Draft{Name: "rules", Content: []byte(`{"allow":["read"]}`)}, 0)
	head, err := s.Activate(ctx, revisions.Activation{Name: "rules", Number: 1}, validateRules)
	if err != nil {
		panic(err)
	}

	// In the following process.
	client, err := revisions.NewClient(server.URL, &http.Client{Transport: bearer("example-token")})
	if err != nil {
		panic(err)
	}
	load := client.Loader("rules")
	r, have, err := load(ctx, revisions.Head{})
	if err != nil {
		panic(err)
	}
	fmt.Println(string(r.Content))
	_, _, err = load(ctx, have)
	fmt.Println(errors.Is(err, revisions.ErrUnchanged))
	err = client.Report(ctx, revisions.Follower{
		Name: "rules", Sequence: have.Sequence, Digest: have.Digest, MaxAge: time.Minute,
	})
	if err != nil {
		panic(err)
	}

	// Back in the serving process.
	c, err := s.Converged(ctx, "rules", head.Sequence)
	if err != nil {
		panic(err)
	}
	fmt.Println(c.Done(), len(c.Applied), c.Applied[0].ID)
	// Output:
	// {"allow":["read"]}
	// true
	// true 1 gateway-1
}

// After an activation, ask who serves it.
func ExampleStore_Converged() {
	ctx := context.Background()
	s, db := openStore(ctx)
	defer func() { _ = db.Close() }()
	if err := revisions.InstallFollowers(ctx, db); err != nil {
		panic(err)
	}
	var head revisions.Head
	var heads []revisions.Head
	for latest := range int64(2) {
		_, _ = s.Append(ctx, revisions.Draft{Name: "rules", Content: fmt.Appendf(nil, "v%d", latest+1)}, latest)
		var err error
		head, err = s.Activate(ctx, revisions.Activation{Name: "rules", Number: latest + 1, ExpectActive: latest},
			func(context.Context, string, []byte) error { return nil })
		if err != nil {
			panic(err)
		}
		heads = append(heads, head)
	}

	// One process applied the second version, one is still on the first.
	for i, id := range []string{"old", "new"} {
		err := s.Report(ctx, revisions.Follower{
			ID: id, Name: "rules", Sequence: heads[i].Sequence, Digest: heads[i].Digest, MaxAge: time.Minute,
		})
		if err != nil {
			panic(err)
		}
	}
	c, err := s.Converged(ctx, "rules", head.Sequence)
	if err != nil {
		panic(err)
	}
	fmt.Println("done:", c.Done())
	// Compare with the processes that should be there.
	fmt.Println("missing:", c.Missing("new", "old", "spare"))
	for _, f := range c.Applied {
		fmt.Println("applied:", f.ID)
	}
	for _, f := range c.Behind {
		fmt.Println("behind:", f.ID)
	}

	// The old process is gone for good.
	if err := s.Forget(ctx, "rules", "old"); err != nil {
		panic(err)
	}
	c, err = s.Converged(ctx, "rules", head.Sequence)
	if err != nil {
		panic(err)
	}
	fmt.Println("done:", c.Done())
	// Output:
	// done: false
	// missing: [spare]
	// applied: new
	// behind: old
	// done: true
}
