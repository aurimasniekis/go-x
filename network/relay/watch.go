package relay

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// interfaceCheck is how often Run looks whether the interface it serves is
// still the one it started on.
const interfaceCheck = 5 * time.Second

// watch returns once the interface the sockets were bound to is gone or was
// recreated: they would stay silent for ever. A binding goes by the index, so a
// renamed interface or a changed address is no such loss. A list that cannot be
// read says nothing either way.
func (c *client) watch(ctx context.Context, device netInterface, interfaces func() ([]netInterface, error)) error {
	tick := time.NewTicker(interfaceCheck)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("relay: stopped: %w", ctx.Err())
		case <-tick.C:
		}
		all, err := interfaces()
		if err != nil {
			c.warn.warn("relay: interface not checked", "error", err)
			continue
		}
		if err := lost(all, device); err != nil {
			return err
		}
	}
}

// lost reports how device is missing from all, or nil while it is there.
func lost(all []netInterface, device netInterface) error {
	if i := slices.IndexFunc(all, func(i netInterface) bool { return i.name == device.name }); i >= 0 && all[i].index != device.index {
		return fmt.Errorf("%w: %s was recreated, its index changed from %d to %d",
			ErrInterfaceLost, device.name, device.index, all[i].index)
	}
	if !slices.ContainsFunc(all, func(i netInterface) bool { return i.index == device.index }) {
		return fmt.Errorf("%w: %s (index %d) is gone", ErrInterfaceLost, device.name, device.index)
	}
	return nil
}
