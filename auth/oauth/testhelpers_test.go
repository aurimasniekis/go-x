package oauth_test

import "github.com/aurimasniekis/go-x/ratelimit"

func newBucket(rate float64, burst int) *ratelimit.Bucket {
	return ratelimit.NewBucket(rate, burst, ratelimit.WithClock(newClock().Now))
}
