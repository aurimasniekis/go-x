package core

import (
	"bytes"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

func TestSubscriptionLineTooLong(t *testing.T) {
	t.Parallel()
	conn, fake := fakecore.Pipe(fakecore.Hello{}, func(f *fakecore.Core, r fakecore.Request) bool {
		_ = f.Reply(r, map[string]any{"seq": 1, "channel": 3, "terminals": []any{}})
		return true
	})
	c, err := NewClient(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Close()
		<-fake.Done()
	})
	s, err := c.Subscribe(t.Context(), SubscribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	s.lines.Max = 64
	if err := fake.Send(3, wire.Data, bytes.Repeat([]byte("x"), 65)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Next(t.Context()); !errors.Is(err, ErrProtocol) {
		t.Fatalf("next: %v", err)
	}
	if _, err := s.Next(t.Context()); !errors.Is(err, ErrClosed) {
		t.Fatalf("next after: %v", err)
	}
}

func FuzzDecodeNotification(f *testing.F) {
	seeds := []string{
		`{"jsonrpc":"2.0","method":"event","params":{"seq":2,"type":"created","terminal":"t1","data":{"address":"t1","labels":{"a":"b"}}}}`,
		`{"method":"event","params":{"seq":3,"type":"labels","terminal":"t1","data":{"labels":{},"record":{"address":"t1"}}}}`,
		`{"method":"event","params":{"seq":4,"type":"lost","terminal":"t1","data":{"reason":"signaled","exit_code":null}}}`,
		`{"method":"event","params":{"seq":5,"type":"status","terminal":"t1","data":{"status":null,"records":{}}}}`,
		`{"method":"event","params":{"seq":6,"type":"foreground","terminal":"t1","data":null}}`,
		`{"method":"event","params":{"seq":7,"type":"removed","terminal":"t1","data":{}}}`,
		`{"method":"missed","params":{"seq":9,"terminals":[{"address":"t2"}]}}`,
		`{"method":"heartbeat","params":{"seq":9}}`,
		`{"method":"event","params":[]}`,
		`[]`,
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, line []byte) {
		v := NewView(Snapshot{Labels: map[string]string{"a": "b"}})
		ev, err := decodeNotification(line)
		if err != nil {
			return
		}
		v.Apply(ev)
		terms := v.Terminals()
		for i := range terms {
			if _, ok := v.Terminal(terms[i].Address); !ok {
				t.Fatalf("terminal %q listed but not held", terms[i].Address)
			}
		}
		if v.Len() != len(v.Terminals()) {
			t.Fatal("length mismatch")
		}
	})
}
