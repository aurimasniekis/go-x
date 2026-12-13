package token_test

import (
	"fmt"
	"testing"

	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/token/tokentest"
)

type testScope struct {
	Role  string
	Perms []string
}

func TestMemoryStore(t *testing.T) {
	t.Parallel()
	tokentest.Run(t, func(*testing.T) token.Store[testScope] {
		return token.NewMemoryStore[testScope]()
	}, func(i int) testScope {
		return testScope{Role: fmt.Sprint("role", i), Perms: []string{"read", fmt.Sprint("p", i)}}
	})
}

func TestZeroMemoryStore(t *testing.T) {
	t.Parallel()
	tokentest.Run(t, func(*testing.T) token.Store[string] {
		return new(token.MemoryStore[string])
	}, func(i int) string { return fmt.Sprint("scope", i) })
}
