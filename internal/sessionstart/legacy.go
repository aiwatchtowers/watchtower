package sessionstart

import (
	"context"
	"fmt"
	"time"

	"watchtower/internal/sessionhost"
)

// The earlier darwin session hosts (#3134, owner ask #2687). Before the
// host socket moved to the per-user temp folder whatever TMPDIR says, a
// client inside an agent session (no TMPDIR) started a second host at /tmp,
// and runs launched there may still be live. Every reader here that decides
// whether a row has a live run asks those hosts too (only asked, never
// started): a live run there blocks a relaunch (refused with
// LegacyRunError, never adopted), counts as live for placement, cleanup and
// the Runs snapshot, and a stop stops it there. A legacy host with no socket
// file or nothing listening has no live run; one that does not answer is an
// error, never "not running".

// LegacyRunError refuses to relaunch a row whose live run is in an earlier
// session host.
type LegacyRunError struct{ Socket string }

func (e *LegacyRunError) Error() string {
	return "This session still runs in an earlier session host (" + e.Socket + "); stop it there or Start fresh."
}

// legacySockets is d.LegacySockets, else the earlier hosts of the default
// socket when Socket is it (or ""); none for another Socket.
func (d Deps) legacySockets() []string {
	if d.LegacySockets != nil {
		return d.LegacySockets
	}
	primary, err := sessionhost.DefaultSocket()
	if err != nil || (d.Socket != "" && d.Socket != primary) {
		return nil
	}
	// The default socket, named or not (the daemon's hub port names it):
	// its earlier hosts.
	return sessionhost.LegacySockets(primary)
}

// legacyLive is this scope's live runs in the earlier hosts.
func (d Deps) legacyLive(ctx context.Context) ([]sessionhost.LegacyRun, error) {
	sockets := d.legacySockets()
	if len(sockets) == 0 {
		return nil, nil
	}
	runs, err := sessionhost.LegacyLive(ctx, sockets, d.scope())
	if err != nil {
		return nil, fmt.Errorf("asking the earlier session host: %w", err)
	}
	return runs, nil
}

// legacyRunOf is row's newest live run in the earlier hosts.
func (d Deps) legacyRunOf(ctx context.Context, row int64) (sessionhost.LegacyRun, bool, error) {
	runs, err := d.legacyLive(ctx)
	if err != nil {
		return sessionhost.LegacyRun{}, false, err
	}
	var best sessionhost.LegacyRun
	found := false
	for _, r := range runs {
		if r.Info.Row == row && (!found || r.Info.Launch > best.Info.Launch) {
			best, found = r, true
		}
	}
	return best, found, nil
}

// refuseLegacy is a *LegacyRunError when row runs in an earlier host.
func (d Deps) refuseLegacy(ctx context.Context, row int64) error {
	r, ok, err := d.legacyRunOf(ctx, row)
	if err != nil {
		return err
	}
	if ok {
		return &LegacyRunError{Socket: r.Socket}
	}
	return nil
}

// stopLegacy stops row's live runs in every earlier host (launch != 0: only
// that launch; stopped reports whether one was). A host that cannot be
// asked is an error.
func (d Deps) stopLegacy(ctx context.Context, row int64, launch uint64) (stopped bool, err error) {
	// Bounded: an earlier host that answers the hello and then stalls is an
	// error, never a stop without end (the CLI's context has no deadline).
	ctx, cancel := context.WithTimeout(ctx, 2*sessionhost.LegacyTimeout()+stopExitWait)
	defer cancel()
	for _, socket := range d.legacySockets() {
		c, err := sessionhost.DialLegacy(ctx, socket)
		if err != nil {
			return stopped, fmt.Errorf("asking the earlier session host: %w", err)
		}
		if c == nil {
			continue
		}
		list, err := c.List(ctx)
		if err != nil {
			_ = c.Close()
			return stopped, fmt.Errorf("listing the earlier session host at %s: %w", socket, err)
		}
		info, ok := findRun(list, d.scope(), row)
		if !ok || info.Exited || (launch != 0 && info.Launch != launch) {
			_ = c.Close()
			continue
		}
		err = stopLaunchOn(ctx, c, d.scope(), row, info.Launch)
		_ = c.Close()
		if err != nil {
			return stopped, fmt.Errorf("stopping session %d in the earlier session host at %s: %w", row, socket, err)
		}
		stopped = true
	}
	return stopped, nil
}

// withLegacyRuns adds the earlier hosts' live runs of this scope to runs
// (the primary host's run of a row wins).
func withLegacyRuns(runs map[int64]time.Time, legacy []sessionhost.LegacyRun) map[int64]time.Time {
	if runs == nil && len(legacy) > 0 {
		runs = map[int64]time.Time{}
	}
	for _, r := range legacy {
		if _, ok := runs[r.Info.Row]; ok {
			continue
		}
		var at time.Time
		if r.Info.StartedAtMs > 0 {
			at = time.UnixMilli(r.Info.StartedAtMs)
		}
		runs[r.Info.Row] = at
	}
	return runs
}
