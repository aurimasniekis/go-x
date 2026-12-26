package settings_test

import (
	"context"
	"database/sql"
	"math"

	"github.com/aurimasniekis/go-x/settings"
)

func nan() float64 { return math.NaN() }

// racingQ runs race just before the write of the section row, as a concurrent
// writer would between Put's read and write.
type racingQ struct {
	settings.Querier
	race string
}

func (r racingQ) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if _, err := r.Querier.ExecContext(ctx, r.race); err != nil {
		return nil, err
	}
	return r.Querier.ExecContext(ctx, query, args...)
}
