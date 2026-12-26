package sessionstart

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
)

// Stop's wait for the exit after the Stopping answer: the host's grace
// (SIGHUP, then SIGKILL after 3 s) with room to spare, read every
// stopExitPoll.
const (
	stopExitWait = 10 * time.Second
	stopExitPoll = 100 * time.Millisecond
)

// ErrStopNoExit means the host took the Stop request, but its run had not
// exited within stopExitWait, so it was not forgotten. It is the port
// contract's handlers.ErrStopNoExit (the phone's close reads it as the agent
// not stopping).
var ErrStopNoExit = handlers.ErrStopNoExit

// Stop stops a session the owner asked to stop (phone or Desktop): a host
// Stop request, never a signal of its own, so the host's Exit for it carries
// requested: true (the Desktop maps it to closedByApp: no PROJ-18 cleanup).
// Once the exit is reported the run is forgotten. A session not running in
// this workspace's scope is left as it is (nil). Its runs still live in an
// earlier session host (#3134) are stopped there the same way.
func Stop(ctx context.Context, d Deps, sessionID int64) error {
	// An earlier host that cannot be asked stops nothing, the primary run
	// included (fail closed).
	if _, err := d.legacyLive(ctx); err != nil {
		return err
	}
	c, done, err := d.lease(ctx)
	if err != nil {
		return err
	}
	err = stopOn(ctx, c, d.scope(), sessionID)
	done(err)
	if err != nil {
		return err
	}
	_, err = d.stopLegacyIn(ctx, "", sessionID, 0)
	return err
}

func stopOn(ctx context.Context, c *sessionhost.Client, scope string, sessionID int64) error {
	return stopLaunchOn(ctx, c, scope, sessionID, 0)
}

// ErrRunChanged is StopLaunch's answer for a session whose live run is not
// the launch the caller observed (relaunched since): nothing is stopped. It
// is the port contract's handlers.ErrRunChanged.
var ErrRunChanged = handlers.ErrRunChanged

// hostStopper is the part of a session host client a stop uses
// (*sessionhost.Client; a fake in tests for answers a live host only gives in
// a race).
type hostStopper interface {
	List(ctx context.Context) ([]sessionhost.SessionInfo, error)
	Stop(ctx context.Context, r sessionhost.StopReq) (alreadyExited bool, err error)
	Forget(ctx context.Context, row int64, run string) error
}

// stopLaunchOn is stopOn that, with launch != 0, stops only that launch.
func stopLaunchOn(ctx context.Context, c hostStopper, scope string, sessionID int64, launch uint64) error {
	list, err := c.List(ctx)
	if err != nil {
		return fmt.Errorf("listing the session host: %w", err)
	}
	info, ok := findRun(list, scope, sessionID)
	if !ok || info.Exited {
		if launch != 0 {
			return ErrRunChanged
		}
		return nil
	}
	if launch != 0 && info.Launch != launch {
		return ErrRunChanged
	}
	already, err := c.Stop(ctx, sessionhost.StopReq{Row: info.Row, Run: info.Run, Launch: info.Launch})
	if err != nil {
		if launch != 0 && staleStopRefusal(err) {
			return ErrRunChanged
		}
		return fmt.Errorf("stopping session %d: %w", sessionID, err)
	}
	if already && launch != 0 { // it had exited before the request: nothing was stopped
		return ErrRunChanged
	}
	deadline := time.NewTimer(stopExitWait)
	defer deadline.Stop()
	tick := time.NewTicker(stopExitPoll)
	defer tick.Stop()
	for {
		list, err := c.List(ctx)
		if err != nil {
			return fmt.Errorf("listing the session host: %w", err)
		}
		if exited(list, info) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err() //nolint:wrapcheck // the caller's own cancellation
		case <-deadline.C:
			return ErrStopNoExit
		case <-tick.C:
		}
	}
	// The Desktop's pane forgets the run too when it sees the exit; a run
	// it forgot first is not an error.
	var he *sessionhost.HostError
	if err := c.Forget(ctx, info.Row, info.Run); err != nil && !errors.As(err, &he) {
		return fmt.Errorf("forgetting session %d: %w", sessionID, err)
	}
	return nil
}

// forgetLaunchOn forgets the exited record of the session's launch, the
// Forget a stopLaunchOn that ran out of time did not get to.
func forgetLaunchOn(ctx context.Context, c hostStopper, scope string, sessionID int64, launch uint64) error {
	list, err := c.List(ctx)
	if err != nil {
		return fmt.Errorf("listing the session host: %w", err)
	}
	for _, info := range list {
		if info.Scope != scope || info.Row != sessionID || info.Launch != launch || !info.Exited {
			continue
		}
		var he *sessionhost.HostError
		if err := c.Forget(ctx, info.Row, info.Run); err != nil && !errors.As(err, &he) {
			return fmt.Errorf("forgetting session %d: %w", sessionID, err)
		}
	}
	return nil
}

// exited reports whether run is gone or has exited.
func exited(list []sessionhost.SessionInfo, run sessionhost.SessionInfo) bool {
	for _, info := range list {
		if info.Row == run.Row && info.Run == run.Run {
			return info.Exited
		}
	}
	return true
}

// staleStopRefusal reports a host's refusal of a stop because the run or
// launch asked for is not the one it holds (relaunched or forgotten since the
// list was read).
func staleStopRefusal(err error) bool {
	var he *sessionhost.HostError
	return errors.As(err, &he) && (strings.Contains(he.Message, "stop: no session row") || strings.Contains(he.Message, " is launch "))
}
