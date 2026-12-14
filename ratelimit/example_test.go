package ratelimit_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
)

// errBadPassword stands in for a failed credential check.
var errBadPassword = errors.New("bad password")

// Example shows a login check with the persistent backoff, keyed by
// account and by the client's network. Attempt records the attempt before
// the password is checked, so parallel guesses cannot slip past the
// schedule; the attempt is then resolved as a failure or a success.
// checkPassword stands in for the real credential check.
func Example() {
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	throttle := ratelimit.NewBackoff(ratelimit.NewMemoryStore(),
		ratelimit.WithClock(func() time.Time { return now }))

	checkPassword := func(password string) error {
		if password != "correct horse battery staple" {
			return errBadPassword
		}
		return nil
	}
	login := func(user, password, remoteAddr string) string {
		account, network := "acct:"+user, "ip:"+ratelimit.IPKey(remoteAddr)
		attempt, err := throttle.Attempt(ctx, account, network)
		if err != nil {
			return "error" // the attempt is refused: fail closed
		}
		if !attempt.Allowed {
			return fmt.Sprintf("blocked, retry in %v", attempt.RetryAfter)
		}
		if checkPassword(password) != nil {
			_ = attempt.Fail(ctx)
			return "wrong password"
		}
		_ = attempt.Succeed(ctx, account) // reset the account key, never the network key
		return "welcome"
	}

	for range 4 {
		fmt.Println(login("alice", "guess", "192.0.2.10:51000"))
	}
	fmt.Println(login("alice", "correct horse battery staple", "192.0.2.10:51000"))
	now = now.Add(time.Second)
	fmt.Println(login("alice", "correct horse battery staple", "192.0.2.10:51000"))
	// Output:
	// wrong password
	// wrong password
	// wrong password
	// wrong password
	// blocked, retry in 1s
	// welcome
}

// ExampleNewBucket limits each client to 1 request per second with bursts
// of 2. The retry-after value fits a Retry-After header.
func ExampleNewBucket() {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	limiter := ratelimit.NewBucket(1, 2, ratelimit.WithClock(func() time.Time { return now }))

	for range 3 {
		ok, retryAfter := limiter.Allow("client-a")
		fmt.Println(ok, retryAfter)
	}
	ok, _ := limiter.Allow("client-b") // other keys are unaffected
	fmt.Println(ok)
	// Output:
	// true 0s
	// true 0s
	// false 1s
	// true
}

// ExampleWithCeiling caps the total rate of an endpoint while still
// limiting each client: here 10 per second per client, 2 per second in
// total.
func ExampleWithCeiling() {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	limiter := ratelimit.NewBucket(10, 10,
		ratelimit.WithCeiling(2, 2),
		ratelimit.WithClock(func() time.Time { return now }))

	for _, client := range []string{"a", "b", "c"} {
		ok, retryAfter := limiter.Allow(client)
		fmt.Println(client, ok, retryAfter)
	}
	// Output:
	// a true 0s
	// b true 0s
	// c false 500ms
}

// ExampleBucket_Reserve counts only failed attempts: the token taken
// before the attempt is refunded when the attempt succeeds.
func ExampleBucket_Reserve() {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	limiter := ratelimit.NewBucket(1.0/60, 2, ratelimit.WithClock(func() time.Time { return now }))

	attempt := func(succeeds bool) string {
		refund, retryAfter, ok := limiter.Reserve("client")
		if !ok {
			return "refused, retry in " + retryAfter.String()
		}
		if succeeds {
			refund()
			return "ok"
		}
		return "failed"
	}
	fmt.Println(attempt(true))
	fmt.Println(attempt(true))
	fmt.Println(attempt(true))
	fmt.Println(attempt(false))
	fmt.Println(attempt(false))
	fmt.Println(attempt(true))
	// Output:
	// ok
	// ok
	// ok
	// failed
	// failed
	// refused, retry in 1m0s
}

// ExampleNewWindow allows 3 codes per 15 minutes per account.
func ExampleNewWindow() {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	limiter := ratelimit.NewWindow(3, 15*time.Minute, ratelimit.WithClock(func() time.Time { return now }))

	for i := range 4 {
		ok, retryAfter := limiter.Allow("acct:alice")
		fmt.Println(i+1, ok, retryAfter)
		now = now.Add(time.Minute)
	}
	// Output:
	// 1 true 0s
	// 2 true 0s
	// 3 true 0s
	// 4 false 12m0s
}

// ExampleBackoff_Delay prints the default schedule: three free failures,
// then 1 s doubling up to 15 min.
func ExampleBackoff_Delay() {
	b := ratelimit.NewBackoff(ratelimit.NewMemoryStore())
	for _, failures := range []int{1, 3, 4, 5, 6, 10, 13, 14, 50} {
		fmt.Printf("%d: %v\n", failures, b.Delay(failures))
	}
	// Output:
	// 1: 0s
	// 3: 0s
	// 4: 1s
	// 5: 2s
	// 6: 4s
	// 10: 1m4s
	// 13: 8m32s
	// 14: 15m0s
	// 50: 15m0s
}

// ExampleIPKey keys clients by address: IPv4 as is, IPv6 by /64, with any
// port removed.
func ExampleIPKey() {
	for _, addr := range []string{
		"192.0.2.1:51000",
		"[2001:db8:1:2:aaaa::1]:443",
		"2001:db8:1:2:bbbb::2",
		"::ffff:192.0.2.1",
		"not an address",
	} {
		fmt.Printf("%q\n", ratelimit.IPKey(addr))
	}
	// Output:
	// "192.0.2.1"
	// "2001:db8:1:2::/64"
	// "2001:db8:1:2::/64"
	// "192.0.2.1"
	// ""
}

// ExampleIPKeyMask keys IPv4 clients by /24 and IPv6 clients by /48.
func ExampleIPKeyMask() {
	fmt.Println(ratelimit.IPKeyMask("192.0.2.77", 24, 48))
	fmt.Println(ratelimit.IPKeyMask("2001:db8:1:2::1", 24, 48))
	// Output:
	// 192.0.2.0/24
	// 2001:db8:1::/48
}

// ExampleLocks serializes work per key; other keys proceed in parallel.
func ExampleLocks() {
	var locks ratelimit.Locks
	unlock, err := locks.Lock(context.Background(), "acct:alice")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	_, err = locks.Lock(ctx, "acct:alice") // held above, so this gives up
	fmt.Println(err)
	// Output:
	// ratelimit: lock: context deadline exceeded
}

// ExampleBucket_Pause obeys a limit the other side announced, such as a
// server's Retry-After, and uses ReadyAt to know when to try again.
func ExampleBucket_Pause() {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	send := ratelimit.NewBucket(30, 30, ratelimit.WithClock(func() time.Time { return now }))

	// The server answered 429 with "retry after 5 seconds".
	send.Pause("chat:42", 5*time.Second)

	ok, retryAfter := send.Allow("chat:42")
	fmt.Println(ok, retryAfter)
	at, _ := send.ReadyAt("chat:42")
	fmt.Println(at.Sub(now))
	// Output:
	// false 5s
	// 5s
}

// ExampleBucket_ReadyAt asks when the next token is ready without taking
// it, to schedule work instead of polling.
func ExampleBucket_ReadyAt() {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	b := ratelimit.NewBucket(2, 1, ratelimit.WithClock(func() time.Time { return now }))

	at, _ := b.ReadyAt("a")
	fmt.Println("before:", at.Sub(now))
	b.Allow("a")
	at, _ = b.ReadyAt("a")
	fmt.Println("after:", at.Sub(now))
	// Output:
	// before: 0s
	// after: 500ms
}

// ExampleBackoff_FailTx records a failed login in the caller's
// transaction, so the failure commits or rolls back with it. Any store that
// implements TxStore works; the memory store ignores the querier. With a
// SQL store, pass the *sql.Tx.
func ExampleBackoff_FailTx() {
	ctx := context.Background()
	store := ratelimit.NewMemoryStore()
	throttle := ratelimit.NewBackoff(store)

	// In real code q is the *sql.Tx the login already runs in.
	var q ratelimit.Querier
	if err := throttle.FailTx(ctx, q, "acct:alice"); err != nil {
		fmt.Println("error:", err)
		return
	}
	st, _, _ := store.GetTx(ctx, q, "acct:alice")
	fmt.Println(st.Failures)
	// Output: 1
}
