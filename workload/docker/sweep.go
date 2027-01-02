package docker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// Sweep removes the containers, networks and volumes that a platform with this
// name prefix made and that keep does not claim, and those of validations that
// are not running in this Platform. It returns the number of workload
// generations it removed. keep is asked about every generation found, also
// about those of this Platform. The imported helper image and pulled images
// stay.
//
// It knows an object as its own by its labels together with its name, which
// has to be the one that the labels give; it leaves everything else. Two
// programs with one prefix remove each other's.
func (p *Platform) Sweep(ctx context.Context, keep func(id string, generation int64) bool) (int, error) {
	if keep == nil {
		return 0, fmt.Errorf("%w: a nil keep would remove everything", ErrInvalidOption)
	}
	all, err := p.list(ctx, nil)
	if err != nil {
		return 0, err
	}
	found := map[workload][]held{}
	for _, h := range all {
		// The list keeps containers before networks and volumes.
		w, _ := p.owned(h)
		found[w] = append(found[w], h)
	}
	order := slices.SortedFunc(maps.Keys(found), func(a, b workload) int {
		return cmp.Or(cmp.Compare(a.run, b.run), cmp.Compare(a.id, b.id), cmp.Compare(a.generation, b.generation))
	})
	removed := 0
	var errs []error
	for _, w := range order {
		if w.run != "" {
			p.mu.Lock()
			running := p.checks[w.run]
			p.mu.Unlock()
			if running {
				continue
			}
		} else if keep(w.id, w.generation) {
			continue
		}
		if err := ctx.Err(); err != nil {
			errs = append(errs, fmt.Errorf("docker: sweep: %w", err))
			break
		}
		if err := p.removeAll(ctx, found[w]); err != nil {
			errs = append(errs, err)
		} else if w.run == "" {
			removed++
		}
	}
	return removed, errors.Join(errs...)
}
