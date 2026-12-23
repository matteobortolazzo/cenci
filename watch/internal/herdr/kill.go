package herdr

import (
	"context"
	"errors"
	"fmt"
)

// Kill ends the Core terminal at address with `herdr-core kill <address>` against
// the Core listening at socket (HC_SOCKET pinned to the named Core socket path; a
// different Core listening on that same path is not distinguished), under ProbeTimeout and the caller's own deadline,
// whichever is shorter. It takes an address only, never a name: a name could
// resolve to a different terminal than the one the caller verified.
//
// An address that is not a local terminal address of at most 14 characters, or a
// socket that is not an absolute path, is refused before anything runs. A missing
// binary, a timeout, a signal and any non-zero exit, exit 3 (`not_found`)
// included, are errors: the kill could not be confirmed, which is not the same as
// the terminal being gone.
func Kill(ctx context.Context, socket, address string) error {
	if !ValidTerminalHint(address, TerminalScope(socket)) {
		return errors.New("refused to kill a Herdr terminal: invalid terminal address or Core socket")
	}
	if _, err := runCore(ctx, socket, "kill", address); err != nil {
		return fmt.Errorf("herdr-core kill %s: %w", address, err)
	}
	return nil
}

// InspectAt is Inspect for the terminal at address of the Core listening at
// socket: one `herdr-core get <address> --json` with HC_SOCKET pinned to socket,
// so a caller that also calls Kill reads and kills the same Core. An address that
// is not a local terminal address of at most 14 characters, or a socket that is
// not an absolute path, runs nothing and is Unreachable with a zero Terminal.
// Every other outcome is Inspect's.
func InspectAt(ctx context.Context, socket, address string) (Terminal, Result) {
	if !ValidTerminalHint(address, TerminalScope(socket)) {
		return Terminal{}, Unreachable
	}
	return inspect(ctx, socket, address, ProbeTimeout)
}
