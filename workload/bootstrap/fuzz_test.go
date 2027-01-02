package bootstrap_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
)

func FuzzParseConfig(f *testing.F) {
	for _, seed := range []string{
		`{"protocol":1}`, `{"protocol":1,"env":{"A":"b"},"trust_dir":"/t","report":"/r"}`, `{"protocol":2}`, `[`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := bootstrap.ParseConfig(data)
		if err != nil {
			if !errors.Is(err, bootstrap.ErrInvalidConfig) && !errors.Is(err, bootstrap.ErrProtocol) {
				t.Fatalf("error without a sentinel: %v", err)
			}
			return
		}
		b, err := c.Marshal()
		if errors.Is(err, bootstrap.ErrInvalidConfig) {
			return // escaping can make a document too large
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bootstrap.ParseConfig(b); err != nil {
			t.Fatalf("%s: %v", b, err)
		}
	})
}

func FuzzParseRelayConfig(f *testing.F) {
	f.Add([]byte(`{"protocol":1,"listen":"10.0.0.2","ports":[443],"gateway":"a:1","sources":["10.0.0.0/8"]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, err := bootstrap.ParseRelayConfig(data)
		if err != nil && !errors.Is(err, bootstrap.ErrInvalidConfig) && !errors.Is(err, bootstrap.ErrProtocol) {
			t.Fatalf("error without a sentinel: %v", err)
		}
	})
}

func FuzzParsePipeConfig(f *testing.F) {
	f.Add([]byte(`{"protocol":1,"socket":"/s","address":"a:1","max_connections":2}`))
	f.Add([]byte(`{"protocol":1,"socket":"/s","address":"a:1","Address":"b:2"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := bootstrap.ParsePipeConfig(data)
		if err != nil {
			if !errors.Is(err, bootstrap.ErrInvalidConfig) && !errors.Is(err, bootstrap.ErrProtocol) {
				t.Fatalf("error without a sentinel: %v", err)
			}
			return
		}
		b, err := c.Marshal()
		if errors.Is(err, bootstrap.ErrInvalidConfig) {
			return // escaping can make a document too large
		}
		if err != nil {
			t.Fatal(err)
		}
		if again, err := bootstrap.ParsePipeConfig(b); err != nil || again != c {
			t.Fatalf("%s: %+v, %v", b, again, err)
		}
	})
}

// Seeds are small: a whole binary would make every execution slow.
func FuzzVerify(f *testing.F) {
	f.Add([]byte("\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\x3e\x00"))
	f.Add([]byte("#!/bin/sh\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if _, err := bootstrap.Verify(bytes.NewReader(data), int64(len(data))); err == nil {
			return
		} else if !errors.Is(err, bootstrap.ErrInvalidBinary) && !errors.Is(err, bootstrap.ErrTargetMismatch) {
			t.Fatalf("error without a sentinel: %v", err)
		}
	})
}
