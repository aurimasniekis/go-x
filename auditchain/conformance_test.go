package auditchain_test

import (
	"context"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/audit/audittest"
	"github.com/aurimasniekis/go-x/auditchain"
)

// plainSink hides WriteTx: the audittest transaction cases use a fake
// querier that fails the chain-head query, while the real transactional
// path is covered by the tests in tx_test.go.
type plainSink struct{ s *auditchain.Store }

func (p plainSink) Write(ctx context.Context, e audit.Event) error { return p.s.Write(ctx, e) }

func harness(t *testing.T, opts ...auditchain.Option) audittest.Harness {
	t.Helper()
	s, _ := newStore(t, opts...)
	return audittest.Harness{
		Sink:          plainSink{s},
		TimePrecision: time.Microsecond,
		Events: func(ctx context.Context) ([]audit.Event, error) {
			recs, err := s.Query(ctx, auditchain.Filter{})
			if err != nil {
				return nil, err
			}
			out := make([]audit.Event, len(recs))
			for i := range recs {
				out[i] = recs[i].Event
			}
			return out, nil
		},
	}
}

func TestConformancePlain(t *testing.T) {
	t.Parallel()
	audittest.Run(t, func(t *testing.T) audittest.Harness {
		t.Helper()
		return harness(t)
	})
}

func TestConformanceSealed(t *testing.T) {
	t.Parallel()
	audittest.Run(t, func(t *testing.T) audittest.Harness {
		t.Helper()
		return harness(t, auditchain.WithSealer(newKeyring(t)))
	})
}
