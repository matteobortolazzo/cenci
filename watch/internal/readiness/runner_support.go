package readiness

import (
	"errors"
	"fmt"
	"net"
	"syscall"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/worktreeclean"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// CheckDaemonSupport accepts only a positive statement from the actual
// running daemon, independently of its loop-enabled state.
func CheckDaemonSupport(snapshot *watch.StateSnapshot) error {
	if snapshot == nil || !snapshot.LocalModeSupport {
		return errors.New("daemon local mode enforcement unverified; update cenci and run cenci daemon restart")
	}
	return nil
}

// CheckRunnerSupport is setup's pre-write compatibility gate. A fresh
// machine can start a current daemon. A daemon with an event listener but an
// unavailable snapshot cannot be treated as a fresh machine.
func CheckRunnerSupport(repo string) error {
	if err := checkRunningDaemon(CheckDaemonSupport); err != nil {
		return err
	}
	return babysit.CheckLocalModeSupport(repo)
}

const stageRunnerUnsupported = "daemon stage-agent support unverified; update cenci and run cenci daemon restart"

func CheckStageRunnerSupport() error {
	return checkRunningDaemon(func(snap *watch.StateSnapshot) error {
		if snap == nil || !snap.StageAgentSupport {
			return errors.New(stageRunnerUnsupported)
		}
		return nil
	})
}

func checkRunningDaemon(check func(*watch.StateSnapshot) error) error {
	snap, err := worktreeclean.ReadSnapshotWithin(watch.DefaultSocketPath(), probeTimeout)
	switch {
	case err == nil:
		if err := check(snap); err != nil {
			return err
		}
	case errors.Is(err, watch.ErrDaemonUnreachable):
		c, eventErr := net.DialTimeout("unix", ipc.DefaultEventSocketPath(), 200*time.Millisecond)
		if eventErr == nil {
			_ = c.Close()
			return check(nil)
		}
		if !errors.Is(eventErr, syscall.ENOENT) && !errors.Is(eventErr, syscall.ECONNREFUSED) {
			return fmt.Errorf("daemon availability unverified: %w", eventErr)
		}
	default:
		return fmt.Errorf("daemon capability snapshot unreadable; check cenci daemon status: %w", err)
	}
	return nil
}
