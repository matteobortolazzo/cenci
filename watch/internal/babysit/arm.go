package babysit

import (
	"errors"
	"fmt"
	"os"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// armSocketPath is a test seam over ipc.DefaultEventSocketPath (#1094),
// mirroring the package's existing command/execGh/startSupervisor seam
// style (restorable via t.Cleanup). No new --event-socket flag: #966
// decided no new CLI flags on babysit.
var armSocketPath = ipc.DefaultEventSocketPath

// forwardedArmedFmt is the human line for a forwarded arm. It stays here, the
// client's source of truth for outcome strings, which flow's
// babysit-host-supervisor-contract test reads.
const forwardedArmedFmt = "Babysitting PR #%d: request forwarded, the supervisor now runs on the host.\n"

// forwardedLaunch is the sandbox launch identity a forwarded request carries
// (#1135, #1835): the pane the client runs in, the tmux server socket that pane
// lives on and the launch's own ID. The daemon binds the request to the pane's
// host-written @cenci-launch-id (or, with no pane, to an active refine-run record
// for the launch ID); it never trusts these values beyond that comparison.
type forwardedLaunch struct {
	pane     string
	socket   string
	launchID string
}

// forwardedIdentity reads the identity every forwarded request (arm, stop and
// status) sends, from one place so the three kinds can never bind to different
// launches. TMUX_PANE is the pane; the sandbox launcher exports the host
// server's socket as CENCI_TMUX_SOCKET (the daemon validates it on receipt,
// #1431) and this launch's ID per exec as CENCI_LAUNCH_ID (#1252). An unset
// variable reads as empty.
func forwardedIdentity() forwardedLaunch {
	return forwardedLaunch{
		pane:     os.Getenv("TMUX_PANE"),
		socket:   os.Getenv("CENCI_TMUX_SOCKET"),
		launchID: os.Getenv(sandbox.LaunchIDEnvName),
	}
}

// armOnHost sends an arm request for o (with repo already resolved) to the
// host daemon over the event socket and maps the transport outcome onto the
// three user-visible contract outcomes (#1094 Decisions):
//
//   - armed: nil error, a stdout message that the supervisor runs on the
//     host.
//   - not armed: a dial failure (ipc.ErrArmUndelivered, nothing was ever
//     written) or a daemon nack -- a non-nil error; a nack's reason is
//     relayed verbatim, never re-derived or re-worded.
//   - arm status unknown: every other transport failure (write failure,
//     clean EOF with no response, read-deadline timeout, unparseable
//     response) -- textually distinct from "not armed", with the host
//     verification/re-arm command printed (re-arming is safe: Run's lock
//     refuses a duplicate).
func armOnHost(o Options, repo string) error {
	res, err := forwardArm(o, repo)
	if err == nil {
		announce(res)
	}
	return err
}

// forwardArm is armOnHost with its outcome as an ArmResult (#1739, where
// "forwarded"): a daemon ack that reports no outcome is pending (the arm may still
// confirm; the generation is the daemon's and not yet reported, so 0), a nack is
// refused with the daemon's reason verbatim, a request that was never delivered is
// refused, and no reply is unknown. The error is what armOnHost always returned.
func forwardArm(o Options, repo string) (ArmResult, error) {
	res := ArmResult{PR: prNumber(o.PR), Repo: repo, Where: WhereForwarded}
	id := forwardedIdentity()
	req := ipc.ArmRequest{
		PR:         o.PR,
		Repo:       repo,
		Agent:      o.Agent,
		Interval:   o.Interval,
		TmuxPane:   id.pane,
		TmuxSocket: id.socket,
		LaunchID:   id.launchID,
	}

	resp, err := ipc.SendArmRequest(armSocketPath(), req)
	if err != nil {
		if errors.Is(err, ipc.ErrArmUndelivered) {
			res.Outcome, res.Reason = OutcomeRefused, "no cenci daemon reachable on the host event socket"
			return res, fmt.Errorf("not armed: no cenci daemon reachable on the host event socket: %w", err)
		}
		res.Outcome, res.Reason = OutcomeUnknown, "no response from the host daemon before the deadline"
		return res, fmt.Errorf("arm status unknown: no response from the host daemon before the deadline; verify or re-arm from a host tmux pane: cenci babysit %s --agent %s: %w", o.PR, o.Agent, err)
	}
	if !resp.OK {
		res.Outcome, res.Reason = OutcomeRefused, resp.Reason
		return res, fmt.Errorf("not armed: %s", resp.Reason)
	}

	res.Outcome, res.Reason = OutcomePending, "the host daemon accepted the request without reporting a supervisor; check with `cenci babysit status "+o.PR+"` from a host tmux pane"
	return res, nil
}

// stopOnHost forwards a stop for (repo, pr) to the host daemon and maps the
// transport outcome onto three user-visible outcomes (#1390), mirroring
// armOnHost:
//
//   - stopped: nil error and the host-stop line on stdout.
//   - not stopped: a dial failure (nothing was written) or a daemon nack --
//     the reason is relayed verbatim -- with the host command to run.
//   - stop status unknown: every other transport failure, including a clean
//     EOF with no reply (a daemon that predates the kind) and the response
//     deadline; the supervisor may or may not have been stopped, so the host
//     command is printed. Re-running it is safe.
func stopOnHost(repo, pr string) error {
	hostCmd := "cenci babysit stop " + pr
	id := forwardedIdentity()
	resp, err := ipc.SendBabysitStop(armSocketPath(), ipc.BabysitStopRequest{
		PR: pr, Repo: repo, TmuxPane: id.pane, TmuxSocket: id.socket, LaunchID: id.launchID,
	})
	if err != nil {
		if errors.Is(err, ipc.ErrArmUndelivered) {
			return fmt.Errorf("not stopped: no cenci daemon reachable on the host event socket; run `%s` from a host tmux pane: %w", hostCmd, err)
		}
		return fmt.Errorf("stop status unknown: no response from the host daemon before the deadline; verify or stop from a host tmux pane: %s: %w", hostCmd, err)
	}
	if !resp.OK {
		return fmt.Errorf("not stopped: %s; run `%s` from a host tmux pane", resp.Reason, hostCmd)
	}
	fmt.Printf("Stopped babysitting PR #%s on the host.\n", pr)
	return nil
}

// statusOnHost forwards a status read for (repo, pr) to the host daemon and
// prints the reply as the same one JSON line the host command prints (#1390).
// Every failure -- an unreachable daemon, a nack, no reply, an ack without a
// status object -- is an error naming the host command. The daemon relays a hold's
// reason but never its detail (a host path), so the stderr hold line is the bare
// reason (#1711); jsonOnly leaves it out.
func statusOnHost(repo, pr string, jsonOnly bool) error {
	hostCmd := "cenci babysit status " + pr
	id := forwardedIdentity()
	resp, err := ipc.SendBabysitStatus(armSocketPath(), ipc.BabysitStatusRequest{
		PR: pr, Repo: repo, TmuxPane: id.pane, TmuxSocket: id.socket, LaunchID: id.launchID,
	})
	if err != nil {
		if errors.Is(err, ipc.ErrArmUndelivered) {
			return fmt.Errorf("status unavailable: no cenci daemon reachable on the host event socket; run `%s` from a host tmux pane: %w", hostCmd, err)
		}
		return fmt.Errorf("status unavailable: no response from the host daemon before the deadline; run `%s` from a host tmux pane: %w", hostCmd, err)
	}
	if !resp.OK {
		return fmt.Errorf("status unavailable: %s; run `%s` from a host tmux pane", resp.Reason, hostCmd)
	}
	if resp.Status == nil {
		return fmt.Errorf("status unavailable: the host daemon returned no status; run `%s` from a host tmux pane", hostCmd)
	}
	return printStatus(*resp.Status, jsonOnly)
}
