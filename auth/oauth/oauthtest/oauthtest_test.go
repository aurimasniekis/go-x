package oauthtest_test

import (
	"fmt"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/auth/oauth/oauthtest"
)

type payload struct{ Project string }

func TestMemoryStore(t *testing.T) {
	t.Parallel()
	oauthtest.Run(t, func(*testing.T) oauth.Store[payload] {
		return oauth.NewMemoryStore[payload]()
	}, func(i int) payload { return payload{Project: fmt.Sprint("p", i)} })
}
