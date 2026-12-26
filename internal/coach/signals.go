package coach

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/instructions"
	"watchtower/internal/prompts"
	"watchtower/internal/specreview"
)

const (
	// signalWindow is how far back the weekly pass reads its signals.
	signalWindow = 28 * 24 * time.Hour
	// maxSignals caps the signals handed to the model; the newest are kept.
	maxSignals = 400
	// maxSignalRunes cuts one signal's text.
	maxSignalRunes = 600
)

// Signal kinds.
const (
	KindSpecReal   = "spec_real"
	KindSpecNoise  = "spec_noise"
	KindCodeReview = "code_review"
	KindOwnerLine  = "owner_line"
	KindHint       = "hint"
)

// Text destinations of CurrentText: the names the coach's tools, prompt and
// CLI use. coach_proposals stores each as its neutral pair (destination.go,
// migration 00258).
const (
	DestSession       = "session"
	DestProcedure     = "procedure"
	DestChat          = "chat"
	DestPromptAdd     = "prompt_addition"
	DestSettingsAllow = "claude_settings_allow"
	// DestClaudeMDUser is the owner's ~/.claude/CLAUDE.md; a proposal may
	// name it only when Inputs carries its text.
	DestClaudeMDUser = "claude_md_user"
)

// Destinations only a tuning session names (origin 'chat'); all are global. The
// three skill ones carry the skill's name in CurrentText.Skill.
const (
	DestClaudeSkillUser   = "claude_skill_user"
	DestCodexSkillUser    = "codex_skill_user"
	DestPackOverlay       = "pack_overlay"
	DestCodexAgentsMDUser = "codex_agents_md_user"
	DestCodexRulesAllow   = "codex_rules_allow"
)

// The workbench repository files a tuning session may edit (spec §4.3a, owner
// ask #1165): per workbench, inside its own folder only, written by Accept and
// committed by the owner. RepoRelPath spells their paths.
const (
	DestRepoClaudeMD    = "repo_claude_md"    // CLAUDE.md
	DestRepoAgentsMD    = "repo_agents_md"    // AGENTS.md
	DestRepoClaudeSkill = "repo_claude_skill" // .claude/skills/<name>/SKILL.md
	DestRepoCodexSkill  = "repo_codex_skill"  // .agents/skills/<name>/SKILL.md
	DestRepoWorkflow    = "repo_workflow"     // workbenchmethod.FileRel
)

// Signal is one piece of evidence the model may cite. Ref is the citation key
// the model's output is validated against: "ask:<id>#<item key>" (a spec
// review finding), "s<id>" (a workbench session's owner line), "c<id>" (an AI
// chat's), "round:<id>#c<comment id>" (a first-round review comment),
// "hint:<hint id>@wb<workbench id>" (an agentreport hint; hintRef adds
// ":<agent>" to one given for another agent than the default).
type Signal struct {
	Ref         string
	Kind        string
	WorkbenchID int64
	Text        string

	at time.Time
	// counter is a hint's coach signal in this window ("" when its counter
	// did not fire): such a hint cannot back an edit named none (signalFits).
	counter string
	// agents are the agents a hint rests on; nil is not known (backsAgent).
	agents []string
}

// backsAgent is whether the signal may back an edit that only agent reads: a
// hint of other agents' sessions may not.
func (s Signal) backsAgent(agent string) bool {
	return agent == agentreport.AgentAll || s.agents == nil || slices.Contains(s.agents, agent)
}

// CurrentText is one editable destination as it stands. WorkbenchID 0 is
// global; Skill names the skill of a skill destination ("" otherwise). Budget
// is the destination's rune budget; 0 means it is not a text budget (the
// settings allow list).
type CurrentText struct {
	Destination string
	WorkbenchID int64
	PromptID    string
	Skill       string
	Text        string
	Budget      int
	// guessed: Text is from a folder that is a guess (userFile.guessed).
	guessed bool
}

// Inputs is everything the weekly pass shows the model. Accepted are the
// accepted proposals without a v2 no-effect verdict, NoEffect those whose
// verdict is no_effect on a named signal (accepted or rolled back),
// RolledBack the other rolled-back ones (the owner undid them: a reworded
// version must not come back). A pre-v2 row (no signal) judged no_effect
// stays in Accepted or RolledBack: its verdict came from the old noisy
// metric, so the model is never asked to remove it.
type Inputs struct {
	Signals                                        []Signal
	Texts                                          []CurrentText
	Open, Declined, Accepted, NoEffect, RolledBack []db.CoachProposal
}

// userHomeDir is the home directory ~/.claude/settings.json is read from; a
// seam so tests never read the real one.
var userHomeDir = os.UserHomeDir

// Collect gathers the weekly pass's inputs over the last signalWindow. al may
// be nil (no hint signals). Owner text is never logged (FILES-01).
func Collect(ctx context.Context, d *db.DB, al *agentlogdb.DB, read instructions.FeedReader, now time.Time) (Inputs, error) {
	if err := ctx.Err(); err != nil {
		return Inputs{}, err
	}
	since := now.Add(-signalWindow)
	var in Inputs
	var sigs []Signal

	spec, err := specSignals(d, since, now)
	if err != nil {
		return Inputs{}, err
	}
	sigs = append(sigs, spec...)

	comments, err := d.ListFirstRoundReviewCommentsBetween(since, now)
	if err != nil {
		return Inputs{}, err
	}
	for _, c := range comments {
		sigs = append(sigs, Signal{Ref: fmt.Sprintf("round:%d#c%d", c.RoundID, c.CommentID), Kind: KindCodeReview,
			WorkbenchID: c.WorkbenchID, Text: c.Body, at: c.CreatedAt})
	}

	lines, err := instructions.CollectOwnerLines(d, read, since)
	if err != nil {
		return Inputs{}, err
	}
	for _, l := range lines {
		ref := fmt.Sprintf("s%d", l.SessionID)
		if l.ChatID != 0 {
			ref = fmt.Sprintf("c%d", l.ChatID)
		}
		sigs = append(sigs, Signal{Ref: ref, Kind: KindOwnerLine, WorkbenchID: l.WorkbenchID, Text: l.Text, at: l.At()})
	}

	if al != nil {
		hints, err := hintSignals(d, al, since, now)
		if err != nil {
			return Inputs{}, err
		}
		sigs = append(sigs, hints...)
	}

	in.Signals = capSignals(sigs)

	if in.Texts, err = currentTexts(d); err != nil {
		return Inputs{}, err
	}
	if err := loadProposals(d, &in); err != nil {
		return Inputs{}, err
	}
	return in, nil
}

// specSignals turns the owner's marks on finished spec reviews into signals: a
// comment mark is a real problem, a not-useful mark is noise, any other mark
// (and no mark) is skipped. Ref is "ask:<id>#<item key>".
func specSignals(d *db.DB, since, until time.Time) ([]Signal, error) {
	reviews, err := d.ListDoneSpecReviewsBetween(since, until)
	if err != nil {
		return nil, err
	}
	var out []Signal
	for _, r := range reviews {
		marks, err := d.ListSpecReviewMarks(r.AskID)
		if err != nil {
			return nil, err
		}
		if len(marks) == 0 {
			continue
		}
		var res specreview.Result
		if err := json.Unmarshal([]byte(r.Result), &res); err != nil {
			// One malformed row must not stop the weekly pass. Log the ask id
			// only: a decode error can echo the content (FILES-01).
			log.Printf("coach: skipping spec review of ask %d: result is not valid", r.AskID)
			continue
		}
		items := findingTexts(res)
		for key, m := range marks {
			var kind string
			switch m.State {
			case "comment":
				kind = KindSpecReal
			case db.SpecReviewMarkNotUseful:
				kind = KindSpecNoise
			default:
				continue
			}
			text := items[key]
			if text == "" {
				text = m.About
			}
			if text == "" {
				continue
			}
			if kind == KindSpecReal && strings.TrimSpace(m.Body) != "" {
				text += " | owner: " + m.Body
			}
			out = append(out, Signal{Ref: fmt.Sprintf("ask:%d#%s", r.AskID, key), Kind: kind,
				WorkbenchID: r.WorkbenchID, Text: text, at: r.FinishedAt})
		}
	}
	return out, nil
}

// findingTexts maps each item key of a review result to the text the owner saw.
func findingTexts(r specreview.Result) map[string]string {
	m := map[string]string{}
	join := func(parts ...string) string {
		var keep []string
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				keep = append(keep, p)
			}
		}
		return strings.Join(keep, " - ")
	}
	for _, a := range r.Agreements {
		m[a.Key] = join(a.Text, a.Note)
	}
	for _, a := range r.DecidedAlone {
		m[a.Key] = join(a.Text, a.Note)
	}
	for _, b := range r.BlindSpots {
		m[b.Key] = join(b.Text, b.Why)
	}
	for _, c := range r.Checks {
		m[c.Key] = join(c.Question, c.Note)
	}
	return m
}

// hintSignals turns the agentreport hints of each analytics-on workbench that
// carry an Action into signals (Ref: hintRef); a hint whose
// counter fired names its signal and the window's rate.
func hintSignals(d *db.DB, al *agentlogdb.DB, since, now time.Time) ([]Signal, error) {
	ids, err := d.AgentAnalyticsWorkbenchIDs()
	if err != nil {
		return nil, fmt.Errorf("listing workbenches with analytics: %w", err)
	}
	var out []Signal
	for _, id := range ids {
		ov, err := agentreport.BuildOverview(d, al, id, since, now, agentreport.English, agentreport.AgentAll)
		if err != nil {
			return nil, fmt.Errorf("building overview of workbench %d: %w", id, err)
		}
		for _, h := range ov.Hints {
			if strings.TrimSpace(h.Action) == "" {
				continue
			}
			text := strings.TrimSpace(h.Finding) + " Action: " + strings.TrimSpace(h.Action)
			tail := agentsNote(h.Agents)
			if h.Signal != "" {
				tail += " Signal: " + h.Signal + ", now " + signalRate(h.Signal, h.Value) + "."
			}
			if tail != "" {
				// capSignals cuts a long text from the end: keep the tail.
				text = cutRunes(text, maxSignalRunes-utf8.RuneCountInString(tail)) + tail
			}
			out = append(out, Signal{Ref: hintRef(h, id), Kind: KindHint, WorkbenchID: id,
				Text: text, at: now, counter: h.Signal, agents: h.Agents})
		}
	}
	return out, nil
}

// hintRef is a hint's citation key: "hint:<id>@wb<workbench>", with
// ":<agent>" behind it for a hint given per agent (agentreport.Hint.PerAgent)
// that is not the default agent's, so that two agents' hints of one id are
// told apart. The default agent's keeps the short form, as do the refs stored
// before the agent part was.
func hintRef(h agentreport.Hint, wb int64) string {
	ref := fmt.Sprintf("hint:%s@wb%d", h.ID, wb)
	if h.PerAgent && len(h.Agents) == 1 && h.Agents[0] != string(harness.DefaultID) {
		ref += ":" + h.Agents[0]
	}
	return ref
}

// agentsNote names the agents of a hint, so that the model does not aim an
// edit of one agent's file at another's trouble; "" for the default agent
// alone, whose files the actions name.
func agentsNote(agents []string) string {
	if !slices.ContainsFunc(agents, func(a string) bool { return a != string(harness.DefaultID) }) {
		return ""
	}
	tags := make([]string, len(agents))
	for i, a := range agents {
		tags[i] = agentreport.AgentTag(a)
	}
	return " Agents: " + strings.Join(tags, ", ") + "."
}

// signalRate is a signal's value in its unit: owner_wait is a share of
// active time, spec_findings a rate per first-round spec review, every other
// signal a rate per session.
func signalRate(signal string, v float64) string {
	switch signal {
	case agentreport.SignalOwnerWait:
		return fmt.Sprintf("%.0f%% of active time", v*100)
	case agentreport.SignalSpecFindings:
		return fmt.Sprintf("%.2f per first-round spec review", v)
	}
	return fmt.Sprintf("%.2f per session", v)
}

// capSignals orders the signals newest first (ties by ref, then text), keeps
// maxSignals and cuts each text to maxSignalRunes.
func capSignals(sigs []Signal) []Signal {
	sort.SliceStable(sigs, func(i, j int) bool {
		a, b := sigs[i], sigs[j]
		if !a.at.Equal(b.at) {
			return a.at.After(b.at)
		}
		if a.Ref != b.Ref {
			return a.Ref < b.Ref
		}
		return a.Text < b.Text
	})
	if len(sigs) > maxSignals {
		sigs = sigs[:maxSignals]
	}
	for i := range sigs {
		sigs[i].Text = cutRunes(sigs[i].Text, maxSignalRunes)
	}
	return sigs
}

func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// currentTexts lists every owner text field (global session, procedure and
// chat; each workbench's session and procedure), each prompt's additions as
// one text per id, and the allow list of ~/.claude/settings.json and ~/.claude/CLAUDE.md.
func currentTexts(d *db.DB) ([]CurrentText, error) {
	var out []CurrentText
	g, err := d.GetOwnerInstructions()
	if err != nil {
		return nil, err
	}
	out = append(out,
		CurrentText{Destination: DestSession, Text: g.Session, Budget: BudgetOf(DestSession, g.Session)},
		CurrentText{Destination: DestProcedure, Text: g.Procedure, Budget: BudgetOf(DestProcedure, g.Procedure)},
		CurrentText{Destination: DestChat, Text: g.Chat, Budget: BudgetOf(DestChat, g.Chat)})
	wbs, err := d.ListWorkbenches()
	if err != nil {
		return nil, err
	}
	for _, w := range wbs {
		t, err := d.GetWorkbenchInstructions(w.ID)
		if err != nil {
			return nil, err
		}
		out = append(out,
			CurrentText{Destination: DestSession, WorkbenchID: w.ID, Text: t.Session, Budget: BudgetOf(DestSession, t.Session)},
			CurrentText{Destination: DestProcedure, WorkbenchID: w.ID, Text: t.Procedure, Budget: BudgetOf(DestProcedure, t.Procedure)})
	}
	for _, id := range prompts.AllIDs {
		if _, moved := prompts.MovedToBuiltin[id]; moved {
			continue
		}
		adds, err := d.ListPromptAdditions(id)
		if err != nil {
			return nil, err
		}
		if len(adds) == 0 && id != prompts.SpecReview {
			continue // the spec reviewer is always shown: it is the main target
		}
		out = append(out, CurrentText{Destination: DestPromptAdd, PromptID: id,
			Text: joinAdditions(adds), Budget: BudgetOf(DestPromptAdd, "")})
	}
	out = append(out, CurrentText{Destination: DestSettingsAllow, Text: strings.Join(readAllowList(), "\n")})
	if t, ok := readClaudeMDText(); ok {
		out = append(out, t)
	}
	return out, nil
}

// joinAdditions is a prompt's additions as one text, one per line.
func joinAdditions(adds []db.PromptAddition) string {
	lines := make([]string, len(adds))
	for i, a := range adds {
		lines[i] = a.Text
	}
	return strings.Join(lines, "\n")
}

// readAllowList reads permissions.allow of ~/.claude/settings.json, read-only.
// A missing, symlinked or unreadable file, invalid JSON or a different shape
// is an empty list: the coach then has nothing to extend.
func readAllowList() []string {
	home, err := userHomeDir()
	if err != nil || home == "" {
		return nil
	}
	rules, err := readAllowRules(claudeSettingsPath(home))
	if err != nil {
		return nil
	}
	return rules
}

// readClaudeMDText reads ~/.claude/CLAUDE.md, read-only. A missing file is an
// empty text the coach may append to; a symlink, special file, file over
// 256 KB or unreadable one gives no text at all, so no proposal can target it.
func readClaudeMDText() (CurrentText, bool) {
	home, err := userHomeDir()
	if err != nil || home == "" {
		return CurrentText{}, false
	}
	t, err := readClaudeMD(claudeMDPath(home))
	return t, err == nil
}

func loadProposals(d *db.DB, in *Inputs) error {
	all, err := d.ListCoachProposals("open", "declined", "accepted", "rolled_back")
	if err != nil {
		return err
	}
	for _, p := range all {
		switch {
		case p.Verdict == "no_effect" && p.Signal != "" && (p.Status == "accepted" || p.Status == "rolled_back"):
			in.NoEffect = append(in.NoEffect, p)
		case p.Status == "open":
			in.Open = append(in.Open, p)
		case p.Status == "declined":
			in.Declined = append(in.Declined, p)
		case p.Status == "accepted":
			in.Accepted = append(in.Accepted, p)
		case p.Status == "rolled_back":
			in.RolledBack = append(in.RolledBack, p)
		}
	}
	return nil
}
