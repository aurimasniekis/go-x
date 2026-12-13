package tokentest_test

import (
	"fmt"
	"testing"

	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/token/tokentest"
)

type scope struct {
	Roles []string
	Admin bool
}

func TestRunMemoryStore(t *testing.T) {
	t.Parallel()
	tokentest.Run(t, func(*testing.T) token.Store[scope] {
		return token.NewMemoryStore[scope]()
	}, func(i int) scope { return scope{Roles: []string{fmt.Sprint("r", i)}, Admin: i%2 == 0} })
}
