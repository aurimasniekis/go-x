package dist

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
)

// lockPoll is how often lockFile retries a lock another process holds.
const lockPoll = 50 * time.Millisecond

var errLockBusy = errors.New("dist: lock is held")

// lockFile takes an exclusive flock on path, waiting until ctx ends. It keeps a second process on the same cache
// directory from installing or removing the same version at once.
func (m *Manager) lockFile(ctx context.Context, path string) (func(), error) {
	var unlock func()
	err := backoff.Retry(ctx, backoff.Policy{Base: lockPoll, Max: lockPoll, Factor: 1}, func(context.Context) error {
		u, ok, err := tryLockFile(path)
		switch {
		case err != nil:
			return backoff.Permanent(err)
		case !ok:
			return errLockBusy
		}
		unlock = u
		return nil
	}, backoff.WithMaxAttempts(0), backoff.WithAfter(m.clk.After))
	if err != nil {
		return nil, fmt.Errorf("dist: waiting for %s: %w", path, err)
	}
	return unlock, nil
}
