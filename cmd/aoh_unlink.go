package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/dpop"
	"watchtower/internal/externalmcp"
	"watchtower/internal/hub"
	"watchtower/internal/hub/transport"
	"watchtower/internal/mcpoauth"
)

// `watchtower aoh unlink` (AOH Task 35, spec §6.5): the command records the
// request in aoh.json (link.RequestUnlink) and watches; the daemon's host
// runner carries the steps out (link.Unlinker, wired below), so a closed
// terminal, a crash or a restart resumes at the recorded step.
//
// --json --stream (Desktop's "Remove Always-on Host", UI spec §2.7) prints
// one JSON object per line:
//
//	{"event":"step","step":"handback|removing|dropping"}
//	{"event":"waiting","until":"<RFC 3339>"}   the lease expiry in relay time
//	{"event":"waiting_relay"}
//	{"event":"daemon_down"}                    no daemon runs: the removal waits for it
//	{"event":"error","reason":"<sentence>"}    a step failed; the daemon retries
//	{"event":"done","ok":true,"removed":{"name":"…","removed_at":"<RFC 3339>"}}
//	{"event":"done","ok":false,"error":"<class>","reason":"<sentence>"}
//
// A step is printed when it changes, a state (waiting, waiting_relay,
// error) when it changes within the step. done is the last line; error
// classes: refused (under an agent), not_linked, linking, not_removed
// (--gone-for-good with nothing removed), failed.

const aohUnlinkVerb = "remove the always-on host from the workspace"

// aohUnlinkPoll is how often the command reads the daemon's progress.
var aohUnlinkPoll = time.Second

var aohUnlinkCmd = &cobra.Command{
	Use:   "unlink",
	Short: "Remove the always-on host from the workspace",
	Long: `Run on the Mac: what the always-on host did while the Mac was away is
brought back first, then the host loses its write access, the workspace key
is rotated without it, and the link is dropped on this Mac. The host erases
its keys and sign-ins the next time it is online. The Watchtower daemon
carries the removal out; this command records it and follows it (closing it
does not stop the removal).

--gone-for-good also deletes the host's workspace copy on the relay at once
instead of 30 days after the removal; use it when the host is lost or
broken. Run after a removal, it does that for the removed host; with
several removed hosts, --link names one (its workspace_link_id from
aoh status --json).

Run on the always-on host itself: it unlinks its phones, revokes its
sign-ins and erases its workspace key, without waiting for the Mac.`,
	Args: cobra.NoArgs,
	RunE: runAOHUnlink,
}

var (
	aohUnlinkFlagJSON, aohUnlinkFlagStream, aohUnlinkFlagGone bool
	aohUnlinkFlagLink                                         string
)

func init() {
	aohUnlinkCmd.Flags().BoolVar(&aohUnlinkFlagJSON, "json", false, "print JSON (the final result; with --stream every event)")
	aohUnlinkCmd.Flags().BoolVar(&aohUnlinkFlagStream, "stream", false, "with --json: one JSON line per event")
	aohUnlinkCmd.Flags().BoolVar(&aohUnlinkFlagGone, "gone-for-good", false, "delete the host's workspace copy on the relay now")
	aohUnlinkCmd.Flags().StringVar(&aohUnlinkFlagLink, "link", "", "with --gone-for-good after a removal: the removed host's workspace_link_id (default: every removed host)")
	aohCmd.AddCommand(aohUnlinkCmd)
}

// aohUnlinkOut prints the command's events: JSON lines, the final JSON
// object only, or text.
type aohUnlinkOut struct {
	w            io.Writer
	json, stream bool
	// step and state are the last step and the last state event printed
	// (a state is waiting, waiting_relay, daemon_down or error): each is
	// printed when it changes, and a new step shows its state afresh.
	step, state string
	// daemonDown says no daemon runs to carry the removal out (nil: never
	// asked).
	daemonDown func() bool
}

func (o *aohUnlinkOut) event(m map[string]any, text string) {
	raw, _ := json.Marshal(m)
	switch m["event"] {
	case "done":
	case "step":
		if string(raw) == o.step {
			return
		}
		o.step, o.state = string(raw), ""
	default:
		if string(raw) == o.state {
			return
		}
		o.state = string(raw)
	}
	done := m["event"] == "done"
	switch {
	case o.json && (o.stream || done):
		_, _ = fmt.Fprintln(o.w, string(raw))
	case !o.json && text != "":
		_, _ = fmt.Fprintln(o.w, text)
	}
}

// fail prints a done error and returns the command's error.
func (o *aohUnlinkOut) fail(class, reason string) error {
	o.event(map[string]any{"event": "done", "ok": false, "error": class, "reason": reason}, "")
	err := errors.New(reason)
	if o.json {
		return &exitCodeError{code: 1, err: err}
	}
	return err
}

// aohUnlinkDaemonConfig is the config of the daemon that runs the removal:
// the workspace the link's runner is bound to, --workspace (or the active
// one) only when none is bound yet.
func aohUnlinkDaemonConfig(hubDir string) (*config.Config, error) {
	ws := host.BoundWorkspace(hubDir)
	if ws == "" {
		return loadWorkbenchCLIConfig()
	}
	// Bound: no CLI workspace is needed (nor validated), and a config file
	// that no longer loads does not hide the daemon: its pid file needs
	// only the workspace.
	cfg, err := config.Load(flagConfig)
	if err != nil {
		// WorkspaceDir exits on a data root it cannot find: no probe then.
		if _, rerr := config.DataRoot(); rerr != nil {
			return nil, rerr
		}
		cfg = &config.Config{}
	}
	cfg.ActiveWorkspace = ws
	return cfg, nil
}

func runAOHUnlink(cmd *cobra.Command, _ []string) error {
	o := &aohUnlinkOut{w: cmd.OutOrStdout(), json: aohUnlinkFlagJSON, stream: aohUnlinkFlagStream}
	if err := refuseUnderAgent(aohUnlinkVerb); err != nil {
		return o.fail("refused", err.Error())
	}
	dir, err := hubDir()
	if err != nil {
		return o.fail("failed", err.Error())
	}
	// Resolved on every poll: a runner may bind the link while the
	// command follows it.
	o.daemonDown = func() bool {
		cfg, err := aohUnlinkDaemonConfig(dir)
		return err == nil && !watchmanDaemonRunning(cfg)
	}
	if aohUnlinkFlagLink != "" && !aohUnlinkFlagGone {
		return o.fail("failed", "--link goes with --gone-for-good.")
	}
	return aohUnlink(cmd.Context(), dir, aohUnlinkFlagGone, aohUnlinkFlagLink, time.Now, o)
}

// aohUnlink requests the removal and follows it to its end. linkID (with
// gone, after a removal) picks one removed host ("": every one); a live
// link's removal ignores it.
func aohUnlink(ctx context.Context, dir string, gone bool, linkID string, now func() time.Time, o *aohUnlinkOut) error {
	if linkID != "" {
		// One removed host's row: never the live link, whatever it is.
		return aohMarkGone(ctx, dir, linkID, o)
	}
	st, err := link.RequestUnlink(ctx, dir, gone, now())
	switch {
	case errors.Is(err, link.ErrNotLinked) && gone:
		return aohMarkGone(ctx, dir, "", o)
	case errors.Is(err, link.ErrNotLinked):
		return o.fail("not_linked", "No always-on link on this host.")
	case errors.Is(err, link.ErrUnlinkLinking):
		return o.fail("linking", err.Error())
	case err != nil:
		return o.fail("failed", err.Error())
	}
	if !o.json {
		_, _ = fmt.Fprintln(o.w, "Removal recorded; the Watchtower daemon carries it out (closing this does not stop it).")
	}
	return aohFollowUnlink(ctx, dir, st, o)
}

// aohMarkGone marks removed hosts gone for good: the one of linkID, or
// every one waiting when it is "".
func aohMarkGone(ctx context.Context, dir, linkID string, o *aohUnlinkOut) error {
	marked, err := link.MarkGoneForGood(ctx, dir, linkID)
	if err != nil {
		return o.fail("failed", err.Error())
	}
	if !marked {
		return o.fail("not_removed", "No removed always-on host waits for its workspace copy on the relay to be deleted.")
	}
	o.event(map[string]any{"event": "done", "ok": true, "gone_for_good": true},
		"The removed host's workspace copy on the relay is deleted within a minute (the Watchtower daemon does it).")
	return nil
}

// aohFollowUnlink prints the removal's progress until its link is dropped.
func aohFollowUnlink(ctx context.Context, dir string, req link.State, o *aohUnlinkOut) error {
	tick := time.NewTicker(aohUnlinkPoll)
	defer tick.Stop()
	for {
		st, linked, err := link.Load(dir)
		if err != nil {
			return o.fail("failed", err.Error())
		}
		if !linked || st.WorkspaceLinkID != req.WorkspaceLinkID || st.Unlinking == nil {
			return aohUnlinkDone(dir, req, o)
		}
		o.event(map[string]any{"event": "step", "step": aohUnlinkStep(st.Unlinking.Step)}, aohUnlinkStepText(st.Unlinking.Step))
		if o.daemonDown != nil && o.daemonDown() {
			// The removal is recorded and resumes at this step once a
			// daemon starts; a progress file left by the last one is stale.
			o.event(map[string]any{"event": "daemon_down"},
				"The Watchtower daemon is not running; the removal goes on once it starts.")
		} else if p, ok, err := link.LoadProgress(dir); err == nil && ok && p.Step == st.Unlinking.Step {
			switch {
			case p.Err != "":
				o.event(map[string]any{"event": "error", "reason": p.Err},
					"Couldn't remove the host: "+p.Err+" (the daemon retries)")
			case p.WaitingRelay:
				o.event(map[string]any{"event": "waiting_relay"}, "Waiting for the relay.")
			case !p.WaitUntil.IsZero():
				o.event(map[string]any{"event": "waiting", "until": p.WaitUntil.UTC().Format(time.RFC3339)},
					"Waiting for the always-on host until "+p.WaitUntil.Local().Format("15:04")+".")
			}
		}
		select {
		case <-ctx.Done():
			return o.fail("failed", "stopped following the removal; the Watchtower daemon goes on with it")
		case <-tick.C:
		}
	}
}

// aohUnlinkDone is the end of a followed removal: the removed entry the
// drop wrote for req's link, or, for a removal marked gone for good, no
// entry left (the sweep already deleted the zone).
func aohUnlinkDone(dir string, req link.State, o *aohUnlinkOut) error {
	es, err := link.LoadRemoved(dir)
	if err != nil {
		return o.fail("failed", err.Error())
	}
	for _, e := range es {
		if e.WorkspaceLinkID != req.WorkspaceLinkID {
			continue
		}
		text := "This host was removed from the workspace."
		if e.Role == link.RolePrimary {
			name := e.Name
			if name == "" {
				name = "the always-on host"
			}
			text = fmt.Sprintf("Removed %q. It erases its keys and sign-ins the next time it is online. "+
				"If it never comes back online, run watchtower aoh unlink --gone-for-good; "+
				"if it comes back without the removal, run watchtower aoh unlink on it.", name)
		}
		o.event(map[string]any{"event": "done", "ok": true, "removed": map[string]any{
			"name": e.Name, "removed_at": e.RemovedAt.UTC().Format(time.RFC3339),
		}}, text)
		return nil
	}
	if _, linked, err := link.Load(dir); err == nil && !linked && req.Role == link.RolePrimary {
		// "Gone for good" (asked with this command or marked on the row
		// meanwhile, --link) makes the zone due at once: the daemon's sweep
		// may delete it, and the entry with it, before this poll reads the
		// drop. Nothing else drops a primary's entry that soon.
		o.event(map[string]any{"event": "done", "ok": true, "gone_for_good": true},
			"Removed the always-on host; its workspace copy on the relay is deleted.")
		return nil
	}
	return o.fail("failed", "the workspace link changed while it was being removed")
}

// aohUnlinkStep is the stream's step for a recorded unlink step.
func aohUnlinkStep(step string) string {
	switch step {
	case link.StepHandback:
		return "handback"
	case link.StepRemoved, link.StepRotate:
		return "removing"
	}
	return "dropping"
}

func aohUnlinkStepText(step string) string {
	switch aohUnlinkStep(step) {
	case "handback":
		return "Bringing back what the host did…"
	case "removing":
		return "Taking the host's access away and rotating the workspace key…"
	}
	return "Dropping the link on this host…"
}

// --- the runner's side -----------------------------------------------------

// relay is the runner's relay: the running hub's, else, only while an
// unlink is under way, the stopped hub's own connection (so a removal goes
// on with Mobile off). That one counts as admitted: the removal is no
// gated work, and the relay refuses what the account may not do.
func (s *aohRunnerStarter) relay() (transport.Transport, bool) {
	if t, ok := aohRelay.Get(); t != nil {
		return t, ok
	}
	st, linked, err := link.Load(s.dir)
	if err != nil || !linked || st.Unlinking == nil {
		return nil, false
	}
	t, err := aohRelay.Stopped(s.ctx)
	if err != nil {
		s.logOnce("aoh: no relay connection for the removal: " + err.Error())
		return nil, false
	}
	return t, true
}

// logOnce logs line unless it was the last one logged.
func (s *aohRunnerStarter) logOnce(line string) {
	s.mu.Lock()
	changed := line != s.lastErr
	s.lastErr = line
	s.mu.Unlock()
	if changed {
		s.logger.Print(line)
	}
}

// unlinker is the runner's Task 35 step runner for role.
func (s *aohRunnerStarter) unlinker(role string, keeper *link.Keeper) *link.Unlinker {
	u := &link.Unlinker{
		HubDir: s.dir, Keeper: keeper, Signer: aohRelay, Logf: s.logger.Printf,
		Leave: func(ctx context.Context) error { return journal.Leave(ctx, s.db) },
		Drop:  func() error { return aohDropFiles(s.dir, role) },
		Name: func() string {
			st, ok, err := hub.ReadAOHStatus(s.dir)
			if err != nil || !ok {
				return ""
			}
			return st.PeerName
		},
	}
	if role == link.RoleAOH {
		u.HubOff = func() (bool, error) { return aohRelay.LeaveHub(s.dir) }
		u.Revoke = s.revoke
	}
	return u
}

// aohDropFiles removes the link's files the runner does not own: the
// status block, and on the AOH the DPoP key and its sign-in flows' files
// (oauth.Erase: no verifier is kept).
func aohDropFiles(dir, role string) error {
	names := []string{hub.AOHStatusFileName}
	var errs []error
	if role == link.RoleAOH {
		names = append(names, dpop.KeyFileName)
		errs = append(errs, oauth.Erase(dir))
	}
	for _, n := range names {
		if err := os.Remove(filepath.Join(dir, n)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// aohGrantTimeout bounds one grant's removal in the wipe (Slack's revoke
// alone takes up to 10 s after its refresh).
const aohGrantTimeout = 12 * time.Second

// aohRevokeGrants revokes this host's sign-ins through main's removal of
// each (aohRemoveAccount, credentials first) and its MCP connections'
// grants (as `connections remove` does). Idempotent: a removed account or
// connection is no longer listed.
func aohRevokeGrants(ctx context.Context, cfg *config.Config, database *db.DB, w io.Writer) error {
	accs, conns, err := oauth.HostGrants(ctx, database.DB)
	if err != nil {
		return err
	}
	ids, err := aohAccountIDs(ctx, database.DB)
	if err != nil {
		return err
	}
	var connIDs []int64
	if len(conns) > 0 {
		if connIDs, err = oauth.RemoteConnectionIDs(ctx, database.DB); err != nil {
			return err
		}
	}
	// One grant at a time, each on its own aohGrantTimeout, and a grant
	// starts only with that much of the tick left: a removal deletes its
	// token whatever its revoke did, so it never starts on a spent tick
	// (the rest wait for the next one). The first always starts, so each
	// tick removes at least one.
	var grants []func(context.Context) error
	for _, id := range connIDs {
		grants = append(grants, func(c context.Context) error {
			return aohRemoveConnection(c, cfg, database, id, w)
		})
	}
	for _, a := range accs {
		if id, ok := ids[a.Key]; ok {
			grants = append(grants, func(c context.Context) error {
				if err := aohRemoveAccount(c, cfg, database, a.Source, id, w); err != nil {
					return fmt.Errorf("%s account: %w", a.Source, err)
				}
				return nil
			})
		}
	}
	var errs []error
	for i, remove := range grants {
		if dl, ok := ctx.Deadline(); ok && i > 0 && time.Until(dl) < aohGrantTimeout {
			errs = append(errs, fmt.Errorf("%d grant(s) left for the next tick", len(grants)-i))
			break
		}
		gctx, cancel := context.WithTimeout(ctx, aohGrantTimeout)
		errs = append(errs, remove(gctx))
		cancel()
	}
	return errors.Join(errs...)
}

// aohAccountIDs maps handback_account_map's keys to account ids.
func aohAccountIDs(ctx context.Context, d *sql.DB) (map[string]int64, error) {
	rows, err := d.QueryContext(ctx, `SELECT account_key, account_id FROM handback_account_map`)
	if err != nil {
		return nil, fmt.Errorf("listing this host's accounts: %w", err)
	}
	defer rows.Close()
	ids := map[string]int64{}
	for rows.Next() {
		var k string
		var id int64
		if err := rows.Scan(&k, &id); err != nil {
			return nil, err
		}
		ids[k] = id
	}
	return ids, rows.Err()
}

// aohRemoveConnection revokes and removes an http MCP connection: the
// revocation is best-effort (logged), the secret goes before the row.
func aohRemoveConnection(ctx context.Context, cfg *config.Config, database *db.DB, id int64, w io.Writer) error {
	store := externalmcp.NewSecretStore(cfg.WorkspaceDir(), id)
	if secret, err := store.Load(); err == nil && secret != nil && secret.OAuth != nil && secret.OAuth.RevocationEndpoint != "" {
		if err := mcpoauth.Revoke(ctx, secret.OAuth.RevocationEndpoint,
			secret.OAuth.ClientID, secret.OAuth.ClientSecret, secret.OAuth.RefreshToken); err != nil {
			_, _ = fmt.Fprintf(w, "warning: revoking an MCP connection's grant failed: %v\n", err)
		}
	}
	if err := store.Delete(); err != nil {
		return fmt.Errorf("deleting an MCP connection's secret: %w", err)
	}
	if err := database.RemoveExternalConnection(id); err != nil {
		return fmt.Errorf("removing an MCP connection: %w", err)
	}
	return nil
}

// sweepRemoved finishes removed links about once a minute until ctx ends
// (link.SweepRemoved): a key ring a crash left, and on the primary the
// zones that are due, over the running hub's relay or the stopped hub's.
func (s *aohRunnerStarter) sweepRemoved() {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		s.sweepOnce(time.Now())
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *aohRunnerStarter) sweepOnce(now time.Time) {
	es, err := link.LoadRemoved(s.dir)
	if err != nil {
		s.logOnce("aoh: reading the removed hosts: " + err.Error())
		return
	}
	due := false
	for _, e := range es {
		due = due || e.ZoneDue(now)
	}
	if len(es) == 0 {
		return
	}
	var tr transport.Transport
	if due {
		if t, _ := aohRelay.Get(); t != nil {
			tr = t
		} else if t, err := aohRelay.Stopped(s.ctx); err == nil {
			tr = t
		}
	}
	if err := link.SweepRemoved(s.ctx, s.dir, tr, now); err != nil {
		s.logOnce("aoh: finishing a removed host: " + err.Error())
	}
}

// aohHubStatusNote is `hub status`'s AOH line: removed true and "This host
// was removed from the workspace" once a removal erased this always-on
// host, the suspicion while it only suspects one.
func aohHubStatusNote(dir string, block *hub.AOHStatus) (removed bool, line string) {
	if block != nil {
		for _, r := range block.Reasons {
			if r == hub.AOHReasonRemovedSuspected {
				return false, "\nalways-on host: removed_suspected (the relay refuses this host; it keeps its keys and retries)"
			}
		}
		return false, ""
	}
	es, err := link.LoadRemoved(dir)
	if err != nil {
		return false, ""
	}
	for _, e := range es {
		if e.Role == link.RoleAOH {
			return true, "\nThis host was removed from the workspace."
		}
	}
	return false, ""
}
