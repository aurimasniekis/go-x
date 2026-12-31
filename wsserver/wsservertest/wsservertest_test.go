package wsservertest_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/wsserver"
	"github.com/aurimasniekis/go-x/wsserver/wsservertest"
)

func TestRun(t *testing.T) {
	t.Parallel()
	wsservertest.Run(t, func(*testing.T) wsserver.TicketStore {
		return wsserver.NewMemoryTicketStore(nil)
	})
}
