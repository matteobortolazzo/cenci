package herdr

import (
	"context"
	"errors"
)

// Machines reads the current Core and its configured peers once, without
// subscribing to events or starting a server. The empty key identifies the
// local Core. A connection state alone cannot establish launch ownership.
func Machines(ctx context.Context) (map[string]Machine, error) {
	o := observer{settings: defaults()}
	c, machines := o.connect(ctx, Endpoint())
	if c != nil {
		c.close()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if machines == nil {
		return nil, errors.New("the Herdr Core machine list is unavailable")
	}
	return machines, nil
}
