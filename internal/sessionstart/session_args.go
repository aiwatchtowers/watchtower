package sessionstart

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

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

	// resolved: Env answers the binary and the home without a login shell
	// (resolve).
	resolved bool
}

// resolve asks for everything a launch of agent needs from a login shell,
// once: its binary and its home (harness.LaunchHomes). The two run side by
// side, so a shell that hangs costs one harness.LoginShellTimeout, and ctx
// ends both. No binary is harness.ErrBinaryNotFound.
func (h LaunchHost) resolve(ctx context.Context, agent harness.Harness) (LaunchHost, error) {
	if h.resolved {
		return h, nil
	}
	env := h.Env
	env.LoginShell = &harness.LoginShellLimit{Ctx: ctx, Timeout: harness.LoginShellTimeout}
	homes, hasHome := harness.As[harness.LaunchHomes](agent)
	homeCtx, noHome := context.WithCancel(ctx)
	defer noHome()
	var wg sync.WaitGroup
	if hasHome {
		wg.Go(func() {
			home := homes.ResolveLaunchHome(homeCtx, env)
			h.Env.LaunchHome = &home
		})
	}
	bin, _ := agent.Setup().Binary(env)
	if bin == "" {
		noHome()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return h, fmt.Errorf("%s launch: %w", agent.Info().DisplayName, err)
	}
	if bin == "" {
		return h, harness.ErrBinaryNotFound
	}
	overrides := maps.Clone(h.Env.Overrides)
	if overrides == nil {
		overrides = map[harness.ID]harness.Override{}
	}
	o := overrides[agent.ID()]
	o.Binary = func() (string, error) { return bin, nil }
	overrides[agent.ID()] = o
	h.Env.Overrides, h.resolved = overrides, true
	return h, nil
}

// hookNoticeHead and hookNoticeTail frame the one sentence a start notice
// says about hooks that did not go in (hookNotice), so the next launch finds
// and replaces exactly it (withHookNotice).
const (
	hookNoticeHead = "Watchtower's %s hooks are not installed, so the board will not follow this session: "
	hookNoticeTail = ". Watchtower tries again at the next start."
)

// checkNoticeHead and checkNoticeTail frame the sentence for a session that
// starts anew although an earlier conversation could exist
// (harness.LaunchArgs.Unchecked).
const (
	checkNoticeHead = "Watchtower could not check for an earlier %s conversation of this session: "
	checkNoticeTail = ". A new conversation starts."
)

// freshNoticeHead and freshNoticeTail frame the sentence for a session that
// was opened again and has no conversation to go back to (freshNotice).
const (
	freshNoticeHead = "This %s session started fresh: "
	freshNoticeTail = ". Your next message begins a new conversation."
)

// Why a session started fresh. Swift: HookNotice. The first is also the next
// try's, when the launch that gave a lost conversation up did not start.
const (
	freshNoConversation   = "it has no saved conversation"
	freshConversationGone = "its saved conversation is gone"
)

func freshNotice(agent harness.Harness, why string) string {
	return fmt.Sprintf(freshNoticeHead, agent.Info().DisplayName) + why + freshNoticeTail
}

func checkNotice(agent harness.Harness, why string) string {
	return fmt.Sprintf(checkNoticeHead, agent.Info().DisplayName) + why + checkNoticeTail
}

func hookNotice(agent harness.Harness, err error) string {
	return fmt.Sprintf(hookNoticeHead, agent.Info().DisplayName) + err.Error() + hookNoticeTail
}

// withHookNotice is the start notice held with agent's sentences of earlier
// launches (hookNotice, checkNotice, freshNotice), every copy of them, replaced by
// sentence, this launch's ("" = it has none). A sentence runs from its tail
// back to the nearest head of its kind; everything else (the placement, the
// setup command, a head without its tail) stays. The setup command's line
// ends with the command the owner copies, so the sentence goes before it.
// Swift twin: HookNotice (HookNotice.swift); both run
// testdata/start_notice.json.
func withHookNotice(held string, agent harness.Harness, sentence string) string {
	kept := []string{held}
	for _, frame := range [][2]string{{hookNoticeHead, hookNoticeTail}, {checkNoticeHead, checkNoticeTail},
		{freshNoticeHead, freshNoticeTail}} {
		head := fmt.Sprintf(frame[0], agent.Info().DisplayName)
		for i := 0; i < len(kept); i++ { // the text after a sentence is the next part
			first := strings.Index(kept[i], head)
			if first < 0 {
				continue
			}
			before, after, ok := strings.Cut(kept[i][first+len(head):], frame[1])
			if !ok {
				continue
			}
			before = kept[i][:first+len(head)] + before
			kept = slices.Replace(kept, i, i+1, before[:strings.LastIndex(before, head)], after)
		}
	}
	if len(kept) == 1 && sentence == "" {
		return held
	}
	setup := ""
	for i, part := range kept {
		if at := strings.Index(part, SetupNotRunPrefix); at >= 0 {
			kept[i], setup = part[:at], strings.TrimSpace(part[at:]+" "+setup)
		}
	}
	return joinNotices(append(kept, sentence, setup)...)
}

// joinNotices is the sentences that are not empty, a space between two.
func joinNotices(sentences ...string) string {
	var parts []string
	for _, s := range sentences {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

// SessionArgs is one start of such an agent: its flags (its per-session
// files written), then its user-level setup (WorkbenchSetup.InstallUser),
// which is where its hooks live. Flags that cannot be made are the error and
// nothing may launch; a setup that cannot be written is only the notice for
// the owner: the session works without hooks, its state on the board does
// not follow it. The notice also says when a new conversation starts although
// an earlier one could exist (LaunchArgs.Unchecked). Every start writes the
// setup again, so a moved CLI or a deleted file heals at the next one. The
// setup goes into the home the launch answered (LaunchArgs.Home), never one
// looked up again. ctx ends the lookups of a host not resolved yet. Used by
// this package's starts and by `workbench launch-args`.
func (h LaunchHost) SessionArgs(ctx context.Context, agent harness.Harness, s harness.SessionLaunch) (la harness.LaunchArgs, notice string, err error) {
	launcher, ok := harness.As[harness.CLILauncher](agent)
	if !ok {
		return harness.LaunchArgs{}, "", fmt.Errorf("%s has no launch flags of its own", agent.Info().DisplayName)
	}
	if h, err = h.resolve(ctx, agent); err != nil {
		return harness.LaunchArgs{}, "", err
	}
	s.CLI, s.RuntimeDir, s.MCPCLI, s.MCPArgs = h.CLI, h.RuntimeDir, h.MCPCLI, h.MCPArgs
	if la, err = launcher.CLILaunchArgs(h.Env, s); err != nil {
		return harness.LaunchArgs{}, "", err //nolint:wrapcheck // the module names itself; ErrBinaryNotFound is matched
	}
	if setup, ok := harness.As[harness.WorkbenchSetup](agent); ok {
		env := h.Env
		if la.Home != nil {
			env.LaunchHome = la.Home
		}
		if err := setup.InstallUser(env, h.CLI); err != nil {
			notice = hookNotice(agent, err)
		}
	}
	if la.Unchecked != "" {
		notice = joinNotices(notice, checkNotice(agent, la.Unchecked))
	}
	return la, notice, nil
}

// ConversationRan is harness.SessionLaunch.Ran for conversation sessionID of
// row: the row knows a run of it (db.TerminalRanSQL), or could not be asked,
// or holds another conversation by now. Not knowing counts as a run: the
// agent then says itself that it has no such session, while a wrong "never
// ran" would start an empty conversation in the place of the real one.
func ConversationRan(ctx context.Context, d *db.DB, row int64, sessionID string) bool {
	ran, err := d.TerminalConversationRan(ctx, row, sessionID)
	if err != nil {
		log.Printf("sessionstart: session %d: whether it ran was not read (%s)", row, errClass(err))
	}
	return ran || err != nil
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
// any row exists. The binary and the home found are kept for forSession
// (LaunchHost.resolve): the callers hold a placement or reopen lock there,
// and no login shell runs under one.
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
	if host, err = host.resolve(ctx, h); errors.Is(err, harness.ErrBinaryNotFound) {
		return launchPlan{}, notFound
	} else if err != nil {
		return launchPlan{}, err
	}
	return launchPlan{agent: h, host: &host}, nil
}

// forSession is the launch's flags for the session m on row of workbench wb.
// A failure is recorded on the row like a refused launch (failNotice as in
// launch) and returned: nothing launches. A hook setup that could not be
// written is a sentence in the row's start notice, beside what the start
// already said there, and the launch goes on; a launch whose hooks went in
// takes an earlier launch's sentence out (recordHookNotice). The answer's
// failNotice, for launch, has the sentence too, so a launch that then fails
// does not drop it from the row.
//
// Two launches of one row at once (the Desktop's and this) each write the
// session's files whole, for the same session, workbench and row; the last
// one wins, and the host keeps only one run.
func (p launchPlan) forSession(ctx context.Context, d Deps, wb, row, gen int64, m Mode, failNotice string) (*sessionagent.LaunchArgs, string, error) {
	if p.host == nil {
		return p.args, failNotice, nil
	}
	of := db.SessionLaunch{Gen: gen, Conversation: m.SessionID}
	la, setupNotice, err := p.host.SessionArgs(ctx, p.agent, harness.SessionLaunch{WorkbenchID: wb, SessionID: m.SessionID,
		Env: SessionEnv(row, m.AutomationRunID, m.OriginEnv), Ran: ConversationRan(ctx, d.DB, row, m.SessionID)})
	if errors.Is(err, harness.ErrBinaryNotFound) { // gone since planLaunch
		d.failLaunch(ctx, row, of, failNotice, notFoundReason(agentkind.Kind(m.Agent)))
		return nil, "", &handlers.AgentNotFoundError{Agent: m.Agent}
	}
	if err != nil {
		d.failLaunch(ctx, row, of, failNotice, "the launch could not be prepared: "+err.Error())
		return nil, "", fmt.Errorf("session %d did not launch: %w", row, err)
	}
	if err := d.recordHookNotice(context.WithoutCancel(ctx), row, gen, p.agent, setupNotice); err != nil {
		log.Printf("sessionstart: session %d: the start notice was not recorded (%s)", row, errClass(err))
	}
	if failNotice != "" { // "" leaves the row's notice, and the sentence in it
		failNotice = withHookNotice(failNotice, p.agent, setupNotice)
	}
	return &la, failNotice, nil
}

// recordHookNotice puts what this launch of agent says ("" for nothing)
// into row's start notice (withHookNotice). The write holds only while the
// notice is the one read: another writer's (the Desktop's) wins, and this
// looks at it once more. A row marked for deletion, or launched again since
// this launch (gen, its launch_gen), is left as it is.
func (d Deps) recordHookNotice(ctx context.Context, row, gen int64, agent harness.Harness, sentence string) error {
	for range 2 {
		var held string
		err := d.DB.QueryRowContext(ctx, `SELECT COALESCE(start_notice, '') FROM terminal_sessions
			WHERE id = ? AND launch_gen = ? AND `+db.NotDeletingSQL, row, gen).Scan(&held)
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
		if swapped, err := d.swapStartNotice(ctx, row, gen, held, next); err != nil || swapped {
			return err
		}
	}
	return errors.New("the start notice keeps changing")
}

// swapStartNotice writes next where row still holds held, belongs to the
// launch gen and is not marked for deletion, and reports whether it wrote.
func (d Deps) swapStartNotice(ctx context.Context, row, gen int64, held, next string) (bool, error) {
	res, err := d.DB.ExecContext(ctx, `UPDATE terminal_sessions SET start_notice = NULLIF(?, '')
		WHERE id = ? AND launch_gen = ? AND COALESCE(start_notice, '') = ? AND `+db.NotDeletingSQL, next, row, gen, held)
	if err != nil {
		return false, fmt.Errorf("recording the start notice of session %d: %w", row, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err //nolint:wrapcheck // the caller logs its class only
}

// resumes reports whether a reopen launched with la resumes its
// conversation: always, but for a session that never ran
// (LaunchArgs.NeverRan, which has the row's word in it: ConversationRan),
// which starts with its id instead.
func resumes(la *sessionagent.LaunchArgs) bool { return la == nil || !la.NeverRan }

// failLaunch records a launch that did not run on its row: failNotice, when
// set, replaces the start notice first, so a reader that sees the failure
// sees the notice too. The failure is recorded only while the row still
// holds the launch of.
func (d Deps) failLaunch(ctx context.Context, row int64, of db.SessionLaunch, failNotice, reason string) {
	bg := context.WithoutCancel(ctx)
	if failNotice != "" {
		_ = d.DB.SetTerminalSessionStartNotice(bg, row, failNotice)
	}
	_ = d.launchError(bg, row, of, reason)
}
