package auditbuffer_test

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/auditbuffer"
)

func BenchmarkWrite(b *testing.B) {
	buf := newBuffer(b, tempDB(b), auditbuffer.To(&destination{}), auditbuffer.WithMaxEvents(1<<40), auditbuffer.WithMaxBytes(1<<40))
	i := 0
	for b.Loop() {
		i++
		if err := buf.Write(context.Background(), event(strconv.Itoa(i))); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWriteParallel(b *testing.B) {
	buf := newBuffer(b, tempDB(b), auditbuffer.To(&destination{}), auditbuffer.WithMaxEvents(1<<40), auditbuffer.WithMaxBytes(1<<40))
	var i atomic.Int64
	b.SetParallelism(8)
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if err := buf.Write(context.Background(), event(strconv.FormatInt(i.Add(1), 10))); err != nil {
				b.Error(err)
				return
			}
		}
	})
}

func BenchmarkFlush(b *testing.B) {
	buf := newBuffer(b, tempDB(b), auditbuffer.To(&destination{}))
	i := 0
	for b.Loop() {
		i++
		if err := buf.Write(context.Background(), event(strconv.Itoa(i))); err != nil {
			b.Fatal(err)
		}
		if _, err := buf.Flush(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}
