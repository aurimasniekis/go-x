package ratelimit_test

import (
	"strconv"
	"testing"

	"github.com/aurimasniekis/go-x/ratelimit"
)

func BenchmarkBucketAllow(b *testing.B) {
	bucket := ratelimit.NewBucket(1e9, 1000)
	keys := make([]string, 1024)
	for i := range keys {
		keys[i] = "ip:" + strconv.Itoa(i)
	}
	i := 0
	for b.Loop() {
		bucket.Allow(keys[i%len(keys)])
		i++
	}
}

func BenchmarkWindowAllow(b *testing.B) {
	w := ratelimit.NewWindow(1<<30, 1<<40)
	for b.Loop() {
		w.Allow("key")
	}
}

func BenchmarkIPKey(b *testing.B) {
	for b.Loop() {
		ratelimit.IPKey("[2001:db8:1:2:3:4:5:6]:443")
	}
}
