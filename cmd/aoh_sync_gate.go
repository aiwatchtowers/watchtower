package cmd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"

	"github.com/spf13/cobra"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
)

// errAOHWriting is the refusal of a sync, derive or automation-run command
// on a host linked to an always-on hub while it does not hold the writer
// lease (AOH spec §10 "Writers": the CLI on either host is refused for the
// sync/derive commands without the lease): the other host is the one
// writing the workspace now.
var errAOHWriting = errors.New("refused: the always-on host is writing now — this workspace is linked and this host does not hold the writer lease; nothing was written")

// aohHostHoldsLease reports whether this host holds the writer lease now,
// as the daemon's host runner last published it in the hub dir's
// held-status file (host.ReadHeld: held, written this boot, deadline not
// passed on the boot clock). The CLI and the daemon's own tower (whose
// inbox.act Run Now goes through queueRun) read it alike. Any doubt — no
// hub dir, no file, no runner running (its stop writes not held), a
// reboot since — is not held: a linked host then refuses. Tests replace it.
var aohHostHoldsLease = func() bool {
	dir, err := hubDir()
	return err == nil && host.ReadHeld(dir, aohWorkspace())
}

// aohReadHeldEpoch is host.ReadHeldEpoch: whether this host holds the
// writer lease for a workspace, and its epoch, from one read of the hub
// dir's held-status file. Tests replace it.
var aohReadHeldEpoch = host.ReadHeldEpoch

// errAOHLeaseMoved is the CLI dry run's failure when its end was fenced:
// the writer lease moved to the other host while the run ran, so this
// process wrote no end and the row stays active until the holder's stale
// dry-run sweep ends it (db.MarkStaleDryRuns, past the run's budget + 1
// min).
var errAOHLeaseMoved = errors.New("the writer lease moved to the other host while the dry run ran; " +
	"its end is left to the host that holds the lease now, which ends it once its budget has passed")

// aohCLILeaseProbe is the lease a CLI executor (the dry run's) runs under.
// The hub dir and the workspace are the ones the command opened, read once
// here; each call then reads only files (the dir's link and the
// held-status file, never the database), so the executor may ask it inside
// its finish transaction: unlinked (or no hub dir), held at epoch 0 (no
// lease to lose); linked, held at the published epoch when the held file
// says so, else not held. The held answer and the epoch come from one read
// of the file (aohReadHeldEpoch), so a lease expiring in between can never
// read as held at epoch 0. The executor fences the run's end on it: a
// lease lost, or an epoch changed, since the claim leaves the end to the
// holder (Task 21, AOH spec §6.1). onAOH is the host's role, read once by
// the caller.
func aohCLILeaseProbe(onAOH bool) func() automations.HostLease {
	unlinked := automations.HostLease{Held: true, AOH: onAOH}
	dir, err := hubDir()
	if err != nil {
		return func() automations.HostLease { return unlinked }
	}
	workspace := aohWorkspace()
	var logged sync.Once
	return func() automations.HostLease {
		linked, err := daemon.WorkspaceLinked(dir)
		if !linked {
			return unlinked
		}
		if err != nil {
			// Fail closed: a held file the daemon wrote before the link
			// went unreadable is not trusted.
			logged.Do(func() { log.Printf("automations: %v", aohLinkUnreadable(err)) })
			return automations.HostLease{AOH: onAOH}
		}
		held, epoch := aohReadHeldEpoch(dir, workspace)
		if !held {
			return automations.HostLease{AOH: onAOH}
		}
		return automations.HostLease{Held: true, Epoch: epoch, AOH: onAOH}
	}
}

// aohDaemonWorkspace is, in a daemon process, the workspace its database
// was opened for (set once by useWorkspaceLink, before the daemon's tower
// or phases run): the daemon's own Run Now asks about it, never a config
// the Desktop may have changed since.
var aohDaemonWorkspace string

// aohWorkspace is the workspace this process runs for: --workspace, else
// the config's active one; "" when the config cannot be read (the held
// file then never matches: not held).
func aohWorkspace() string {
	if aohDaemonWorkspace != "" {
		return aohDaemonWorkspace
	}
	if flagWorkspace != "" {
		return flagWorkspace
	}
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return ""
	}
	return cfg.ActiveWorkspace
}

// aohWriterRefusal is errAOHWriting on a linked host (a workspace link, or
// an aoh.json that cannot be read) without the writer lease, nil otherwise
// — always nil without a link, so an unlinked install behaves as before. A
// hub directory that cannot be resolved (no home directory) is no link, as
// for the daemon: no link file can be read there either. An unreadable link
// comes back as linked with its error: refused whatever the held file says
// (aohLinkUnreadable).
func aohWriterRefusal() error {
	dir, err := hubDir()
	if err != nil {
		return nil //nolint:nilerr // no hub dir, no link: the command is not ours to refuse
	}
	linked, err := daemon.WorkspaceLinked(dir)
	switch {
	case !linked:
		return nil
	case err != nil:
		return aohLinkUnreadable(err)
	case aohHostHoldsLease():
		return nil
	}
	return errAOHWriting
}

// aohLinkUnreadable is the refusal on a host whose always-on hub link
// cannot be read (err names the file: aoh.json or the key ring): whether
// this host may write is unknown, so it does not. It is errAOHWriting, with
// the unreadable file said.
func aohLinkUnreadable(err error) error {
	return fmt.Errorf("%w (this host's always-on hub link cannot be read: %v)", errAOHWriting, err)
}

// errAOHMacOnly is the refusal of a run of a slack:live or workbench recipe
// on the always-on host (AUTO-10 amendment, Task 21): such a recipe runs on
// the Mac only, and the host's executor would end the run unstarted.
var errAOHMacOnly = errors.New("refused: this recipe runs only on your Mac, not on the always-on host; nothing was queued")

// aohOnAlwaysOnHost reports whether this host is the workspace's always-on
// host: its hub dir's link names it so. Any doubt (no hub dir, no link, an
// unreadable one) is not: the per-recipe check below is then the primary's.
// Tests replace it.
var aohOnAlwaysOnHost = func() bool {
	dir, err := hubDir()
	if err != nil {
		return false
	}
	st, ok, err := link.Load(dir)
	return err == nil && ok && st.Role == link.RoleAOH
}

// aohRecipeRefusal is aohWriterRefusal for queueing a run of automation a.
// On the always-on host a slack:live or workbench recipe is refused
// outright (errAOHMacOnly). Elsewhere a workbench recipe's runs are local
// to the primary and never journalled (spec §6.1, P16), so they are never
// refused; any other recipe's run row is a replicated row, refused without
// the lease before it is queued.
func aohRecipeRefusal(a *db.Automation) error {
	workbench := a.Scope == string(automations.ScopeWorkbench)
	if (workbench || automations.AutomationSlackLive(a)) && aohOnAlwaysOnHost() {
		return errAOHMacOnly
	}
	if workbench {
		return nil
	}
	return aohWriterRefusal()
}

// aohLeaseVerb is one sync or derive verb refused without the lease, and
// its read-only mode (nil: none), which is let through.
type aohLeaseVerb struct {
	cmd      *cobra.Command
	readOnly func() bool
}

// aohLeaseVerbs are the CLI's sync and derive verbs (spec §10 "Writers"):
// each writes synced or derived rows, so only the lease holder runs it.
// `watchtower sync` checks in runSync itself (its --stop and daemon start
// are not refused). Left open on purpose: `confluence sync` (the daemon's
// Confluence phase, phaseExternalSync, is not lease-gated either, §6.1;
// the verb keeps its own daemon-concurrency check), `targets
// extract/generate` (targets are created on the primary and go through the
// holder, P4), `coach` and `agents` (workbench and analytics tables, not
// replicated), `meeting-prep extract-topics` (it only answers; the Desktop
// caller saves the topics), `backfill` (its one verb, status, reads), and
// every read verb. The automation verbs (`automations run`, `dry-run`,
// `reply`, inbox.act's Run Now) refuse per recipe in aohRecipeRefusal;
// inbox.act's Reply refuses the same two cases in the tower itself
// (inboxfeed pressReply: ActDeps.OnAOH, then ActDeps.Writer), and
// `automations cancel` per run (aohCancelFence).
func aohLeaseVerbs() []aohLeaseVerb {
	return []aohLeaseVerb{
		{cmd: calendarSyncCmd}, {cmd: gmailSyncCmd}, {cmd: jiraSyncCmd}, {cmd: jiraBoardsAnalyzeCmd},
		{cmd: linearSyncCmd}, {cmd: slackBackfillCmd}, {cmd: targetsNextStepCmd},
		{cmd: digestGenerateCmd}, {cmd: peopleGenerateCmd}, {cmd: tracksGenerateCmd}, {cmd: tracksScanCmd},
		{cmd: ideasMineCmd}, {cmd: inboxGenerateCmd},
		{cmd: inboxBackfillMentionsCmd, readOnly: func() bool { return inboxBackfillMentionsFlagDryRun }},
		{cmd: briefingGenerateCmd}, {cmd: dayPlanGenerateCmd}, {cmd: reactionCommandsPollCmd},
		{cmd: catchupRunCmd},
	}
}

func init() {
	for _, v := range aohLeaseVerbs() {
		gateLeaseVerb(v)
	}
}

// gateLeaseVerb makes v's RunE ask aohWriterRefusal first, before the verb
// opens the database or takes any lock; its read-only mode skips the ask.
// The commands set RunE in their declarations (package vars, initialised
// before any init), so the wrap is never overwritten.
func gateLeaseVerb(v aohLeaseVerb) {
	run := v.cmd.RunE
	v.cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if v.readOnly == nil || !v.readOnly() {
			if err := aohWriterRefusal(); err != nil {
				return err
			}
		}
		return run(cmd, args)
	}
}

// useWorkspaceLink turns d's writer-lease gate on when this host has a
// workspace link (daemon.UseWorkspaceLink) and starts the host runner
// (aoh_runner.go), which sets the lease, from the gate's first check that
// finds a finished link — now or when one appears later. Until it is set,
// a linked daemon runs no sync, derive or automation phase. A hub dir that
// cannot be resolved is logged and read as no link.
func useWorkspaceLink(ctx context.Context, d *daemon.Daemon, database *db.DB, cfg *config.Config, workspace string, logger *log.Logger) *aohRunnerStarter {
	dir, err := hubDir()
	if err != nil {
		logger.Printf("aoh: no hub dir (%v); no workspace link is read", err)
		return nil
	}
	s := newAOHRunnerStarter(ctx, d, database.DB, dir, logger)
	s.workspace = workspace
	start := *cfg
	s.cfgAI, s.cfgAgentPath = cfg.AI, start.AgentPath
	aohDaemonWorkspace = workspace
	// The sign-in flows store per-account files in the workspace the
	// database is, not one a config reload may have switched to.
	oc := *cfg
	oc.ActiveWorkspace = workspace
	s.workspaceDir = oc.WorkspaceDir()
	s.oauth = func(z oauth.Zone) *oauth.Host { return aohOAuthHost(&oc, database, dir, z) }
	s.vault, s.memDB = memoryVaultPath(&oc), database
	if flagConfig != "" {
		s.settings = aohSettings(&oc, database, flagConfig, dir, logger, aohRestartFrom(ctx))
	}
	s.revoke = func(ctx context.Context) error { return aohRevokeGrants(ctx, &oc, database, logger.Writer()) }
	go s.sweepRemoved()
	d.SetLinkedHook(s.linked)
	d.UseWorkspaceLink(dir)
	return s
}
