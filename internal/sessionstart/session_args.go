package sessionstart

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionagent"
)

// LaunchHost is what this computer gives a launch whose flags are made per
// session (harness.PerSessionLaunch): the harness Env, the stable watchtower
// CLI the agent's hooks run, what its MCP server runs
// (harness.SessionLaunch.MCPCLI and MCPArgs), and the workspace's folder for
// per-session launch files (harness.SessionLaunch.RuntimeDir).
type LaunchHost struct {
	Env             harness.Env
	CLI, RuntimeDir string
	MCPCLI          string
	MCPArgs         []string
}

// hookNoticeHead and hookNoticeTail frame the one sentence a start notice
// says about hooks that did not go in (hookNotice), so the next launch finds
// and replaces exactly it (withHookNotice).
const (
	hookNoticeHead = "Watchtower's %s hooks are not installed, so the board will not follow this session: "
	hookNoticeTail = ". Watchtower tries again at the next start."
)

func hookNotice(agent harness.Harness, err error) string {
	return fmt.Sprintf(hookNoticeHead, agent.Info().DisplayName) + err.Error() + hookNoticeTail
}

// withHookNotice is the start notice held with agent's hook sentence
// replaced by sentence ("" = the hooks went in); everything else in it (the
// placement, the setup command) stays.
func withHookNotice(held string, agent harness.Harness, sentence string) string {
	parts := make([]string, 0, 3)
	before, rest, found := strings.Cut(held, fmt.Sprintf(hookNoticeHead, agent.Info().DisplayName))
	after := ""
	if found {
		_, after, _ = strings.Cut(rest, hookNoticeTail)
	}
	for _, p := range []string{before, after, sentence} {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	if !found && sentence == "" {
		return held
	}
	return strings.Join(parts, " ")
}

// SessionArgs is one start of such an agent: its flags (its per-session
// files written), then its user-level setup (WorkbenchSetup.InstallUser),
// which is where its hooks live. Flags that cannot be made are the error and
// nothing may launch; a setup that cannot be written is only the notice for
// the owner: the session works without hooks, its state on the board does
// not follow it. Every start writes the setup again, so a moved CLI or a
// deleted file heals at the next one. Used by this package's starts and by
// `workbench launch-args`.
func (h LaunchHost) SessionArgs(agent harness.Harness, s harness.SessionLaunch) (la harness.LaunchArgs, notice string, err error) {
	launcher, ok := harness.As[harness.CLILauncher](agent)
	if !ok {
		return harness.LaunchArgs{}, "", fmt.Errorf("%s has no launch flags of its own", agent.Info().DisplayName)
	}
	s.CLI, s.RuntimeDir, s.MCPCLI, s.MCPArgs = h.CLI, h.RuntimeDir, h.MCPCLI, h.MCPArgs
	if la, err = launcher.CLILaunchArgs(h.Env, s); err != nil {
		return harness.LaunchArgs{}, "", err //nolint:wrapcheck // the module names itself; ErrBinaryNotFound is matched
	}
	if setup, ok := harness.As[harness.WorkbenchSetup](agent); ok {
		if err := setup.InstallUser(h.Env, h.CLI); err != nil {
			notice = hookNotice(agent, err)
		}
	}
	return la, notice, nil
}

// SessionEnv are the entries of an agent launch's environment that the
// session's own `watchtower` processes read: its row, its automation run
// and its background AI origin.
func SessionEnv(row, automationRun int64, origin []string) []string {
	var env []string
	if row != 0 {
		env = append(env, SessionRowEnv+"="+strconv.FormatInt(row, 10))
	}
	if automationRun != 0 {
		env = append(env, AutomationRunEnv+"="+strconv.FormatInt(automationRun, 10))
	}
	return append(env, origin...)
}

// launchPlan is how one agent start gets its binary and flags: args known
// before the row exists (nil for an agent that takes none), or, for an
// agent of harness.PerSessionLaunch, host, which makes them once the
// session's id is known (forSession).
type launchPlan struct {
	args  *sessionagent.LaunchArgs
	agent harness.Harness
	host  *LaunchHost
}

// planLaunch resolves agent's launch as far as it can be without a session,
// writing nothing: a missing binary is *handlers.AgentNotFoundError, before
// any row exists. The binary found is kept for forSession, so the lookup
// (a login shell) runs once.
func planLaunch(ctx context.Context, d Deps, agent agentkind.Kind, wb int64) (launchPlan, error) {
	h, err := harness.Lookup(harness.ID(agent))
	if err != nil || !harness.PerSessionLaunch(h) {
		args, err := sharedLaunchArgs(ctx, d, agent, wb)
		return launchPlan{args: args}, err
	}
	notFound := &handlers.AgentNotFoundError{Agent: string(agent)}
	if d.LaunchHost == nil {
		return launchPlan{}, notFound
	}
	host, err := d.LaunchHost()
	if err != nil {
		return launchPlan{}, fmt.Errorf("%s launch: %w", h.Info().DisplayName, err)
	}
	bin, _ := h.Setup().Binary(host.Env)
	if bin == "" {
		return launchPlan{}, notFound
	}
	overrides := map[harness.ID]harness.Override{}
	for id, o := range host.Env.Overrides {
		overrides[id] = o
	}
	o := overrides[h.ID()]
	o.Binary = func() (string, error) { return bin, nil }
	overrides[h.ID()] = o
	host.Env.Overrides = overrides
	return launchPlan{agent: h, host: &host}, nil
}

// forSession is the launch's flags for the session m on row of workbench wb.
// A failure is recorded on the row like a refused launch (failNotice as in
// launch) and returned: nothing launches. A hook setup that could not be
// written is a sentence in the row's start notice, beside what the start
// already said there, and the launch goes on; a launch whose hooks went in
// takes an earlier launch's sentence out (recordHookNotice).
//
// Two launches of one row at once (the Desktop's and this) each write the
// session's files whole, for the same session, workbench and row; the last
// one wins, and the host keeps only one run.
func (p launchPlan) forSession(ctx context.Context, d Deps, wb, row int64, m Mode, failNotice string) (*sessionagent.LaunchArgs, error) {
	if p.host == nil {
		return p.args, nil
	}
	la, setupNotice, err := p.host.SessionArgs(p.agent, harness.SessionLaunch{WorkbenchID: wb, SessionID: m.SessionID,
		Env: SessionEnv(row, m.AutomationRunID, m.OriginEnv)})
	if errors.Is(err, harness.ErrBinaryNotFound) { // gone since planLaunch
		d.failLaunch(ctx, row, failNotice, notFoundReason(agentkind.Kind(m.Agent)))
		return nil, &handlers.AgentNotFoundError{Agent: m.Agent}
	}
	if err != nil {
		d.failLaunch(ctx, row, failNotice, "the launch could not be prepared: "+err.Error())
		return nil, fmt.Errorf("session %d did not launch: %w", row, err)
	}
	if err := d.recordHookNotice(context.WithoutCancel(ctx), row, p.agent, setupNotice); err != nil {
		log.Printf("sessionstart: session %d: the start notice was not recorded (%s)", row, errClass(err))
	}
	return &la, nil
}

// recordHookNotice puts agent's hook sentence of this launch ("" for none)
// into row's start notice (withHookNotice). The write holds only while the
// notice is the one read: another writer's (the Desktop's) wins, and this
// looks at it once more. A row marked for deletion is left as it is.
func (d Deps) recordHookNotice(ctx context.Context, row int64, agent harness.Harness, sentence string) error {
	for range 2 {
		var held string
		err := d.DB.QueryRowContext(ctx, `SELECT COALESCE(start_notice, '') FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL,
			row).Scan(&held)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading the start notice of session %d: %w", row, err)
		}
		next := withHookNotice(held, agent, sentence)
		if next == held {
			return nil
		}
		res, err := d.DB.ExecContext(ctx, `UPDATE terminal_sessions SET start_notice = NULLIF(?, '')
			WHERE id = ? AND COALESCE(start_notice, '') = ?`, next, row, held)
		if err != nil {
			return fmt.Errorf("recording the start notice of session %d: %w", row, err)
		}
		if n, err := res.RowsAffected(); err != nil || n > 0 {
			return err //nolint:wrapcheck // the caller logs its class only
		}
	}
	return errors.New("the start notice keeps changing")
}

// resumes reports whether a reopen of row resumes its conversation: always,
// but for a session its agent never created (LaunchArgs.NeverRan: the first
// launch failed before it ran), which starts with its id instead. A
// transcript the row knows, or cannot be asked about, is a conversation.
func (d Deps) resumes(row int64, la *sessionagent.LaunchArgs) bool {
	if la == nil || !la.NeverRan {
		return true
	}
	path, err := d.DB.TerminalTranscriptPath(row)
	return err != nil || path.String != ""
}

// failLaunch records a launch that did not run on its row: failNotice, when
// set, replaces the start notice first, so a reader that sees the failure
// sees the notice too.
func (d Deps) failLaunch(ctx context.Context, row int64, failNotice, reason string) {
	bg := context.WithoutCancel(ctx)
	if failNotice != "" {
		_ = d.DB.SetTerminalSessionStartNotice(bg, row, failNotice)
	}
	_ = d.launchError(bg, row, reason)
}
