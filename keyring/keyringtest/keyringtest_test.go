package keyringtest_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/keyring/keyringtest"
)

func TestMemoryStore(t *testing.T) {
	t.Parallel()
	keyringtest.Run(t, func(*testing.T) keyring.KeyStore { return keyring.NewMemoryStore() })
}
