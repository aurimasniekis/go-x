package catest_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
)

func TestRun(t *testing.T) {
	t.Parallel()
	catest.Run(t, func(*testing.T) ca.Store { return ca.NewMemory() })
}

func TestSealer(t *testing.T) {
	t.Parallel()
	s := catest.NewSealer()
	sealed, err := s.Seal([]byte("here"), []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Open([]byte("here"), sealed); err != nil || string(got) != "secret" {
		t.Errorf("Open = %q, %v", got, err)
	}
	if _, err := s.Open([]byte("there"), sealed); !errors.Is(err, catest.ErrOpen) {
		t.Errorf("Open elsewhere = %v", err)
	}
	if _, err := catest.NewSealer().Open([]byte("here"), sealed); !errors.Is(err, catest.ErrOpen) {
		t.Errorf("Open with another key = %v", err)
	}
}

func TestSignerErrors(t *testing.T) {
	t.Parallel()
	s, err := catest.NewSigner(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Sign(canceled, ca.LeafRequest{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Sign = %v", err)
	}
	if _, err := s.Sign(t.Context(), ca.LeafRequest{URIs: []string{"%"}}); err == nil {
		t.Error("Sign accepted a bad URI")
	}
	if _, err := s.Sign(t.Context(), ca.LeafRequest{}); err == nil {
		t.Error("Sign accepted a request without a key")
	}
}
