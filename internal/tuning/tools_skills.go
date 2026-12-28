package tuning

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentreport"
	"watchtower/internal/coach"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/tools"
)

// The skill, instruction and proposal reads of the tuning session (spec §4.2,
// §4.3, §4.3a). Every file is read through the coach's own reader
// (coach.ReadText: a regular UTF-8 file up to 256 KB, no symlink below the
// home folder or the workbench folder), so the chat sees exactly the text a
// proposal would edit. Git state comes only through Deps.CoachEnv's
// RepoState seam, the read-only `git status` cmd wires (COACH-01).

// Agents and scopes of a skill row. The pack's agent is "watchtower": its
// skills ship inside Watchtower and the owner changes them only through an
// overlay.
const (
	agentWatchtower = "watchtower"
	scopeHome       = "home"
	scopeWorkbench  = "workbench"
	scopePack       = "pack"
)

// skillKind is one agent's skills: the home destination, the workbench
// folder's destination and the folder in the workbench folder that holds
// the skills (slash-separated). module marks a harness module's row, whose
// home skill folders come from its Coach facet (coach.ModuleUserSkillDirs).
type skillKind struct {
	agent      agentkind.Kind
	home, repo string
	repoSkills string
	module     bool
}

// skillKinds has a row for every agentkind (TestSkillKinds_EveryAgent): the
// two built-in agents', then one per harness module with skill destinations
// (coach.ModuleSkillKinds). Built per call: the modules register in their
// init, which may run after this package's.
func skillKinds() map[agentkind.Kind]skillKind {
	out := map[agentkind.Kind]skillKind{
		agentkind.Claude: {agentkind.Claude, coach.DestClaudeSkillUser, coach.DestRepoClaudeSkill, ".claude/skills", false},
		agentkind.Codex:  {agentkind.Codex, coach.DestCodexSkillUser, coach.DestRepoCodexSkill, ".agents/skills", false},
	}
	for _, m := range coach.ModuleSkillKinds() {
		k := agentkind.Kind(m.Harness)
		out[k] = skillKind{agent: k, home: m.User, repo: m.Repo, repoSkills: m.RepoDir, module: true}
	}
	return out
}

// moduleSkillKinds are the module rows of kinds, by agent id.
func moduleSkillKinds(kinds map[agentkind.Kind]skillKind) []skillKind {
	var out []skillKind
	for _, a := range slices.Sorted(maps.Keys(kinds)) {
		if kinds[a].module {
			out = append(out, kinds[a])
		}
	}
	return out
}

// unreadableSkills is the note of a skills folder that exists but could not
// be listed: never an all-clear.
const unreadableSkills = "this skills folder could not be read (a symlink, or no permission): its skills are not listed"

// codexTwoFolders is the note of a Codex skill in both folders when the
// coach's own sentence is not at hand (a copy went between the listing and
// the read, so the read succeeded). A module's skill falls back to the
// coach's sentence, coach.SkillInTwoFoldersLine, which names no folder.
const codexTwoFolders = "Codex sees this skill in two folders — remove one copy first."

// repoFolderGone is the note and the row error of a workbench folder that
// is gone (or is not a folder).
const repoFolderGone = "workbench folder not found"

// skillTools are list_skills, get_skill, get_agent_instructions and
// list_coach_proposals.
func skillTools(deps Deps) []*tools.Tool {
	return []*tools.Tool{
		readTool[listSkillsArgs]("list_skills",
			"List the owner's skills: global Claude Code (~/.claude/skills) and Codex (~/.agents/skills, the Codex "+
				"home's) skills, each other agent's home skills, Watchtower's pack skills with the owner's overlay lines, and the workbench folder's "+
				".claude/skills, .agents/skills and each other agent's. destination is what propose_tuning_edit takes; a row without one "+
				"cannot be proposed (its note says why).",
			func(_ context.Context, d *db.DB, b tools.Binding, a listSkillsArgs) (any, error) {
				return listSkills(d, deps, b, a.WorkbenchID)
			}),
		readTool[getSkillArgs]("get_skill",
			"Read one skill's text and the most runes an edit may leave in it. agent: a row's agent from list_skills, or watchtower "+
				"(a pack skill: the shipped text with the owner's overlay); scope home (default) or workbench "+
				"(the workbench folder's copy).",
			func(_ context.Context, d *db.DB, b tools.Binding, a getSkillArgs) (any, error) {
				return getSkill(d, deps, b, a)
			}),
		readTool[listSkillsArgs]("get_agent_instructions",
			"Read the owner's agent instructions with each one's budget: ~/.claude/CLAUDE.md, the Codex AGENTS.md, "+
				"each other agent's own instruction file in its config folder (when it has one), "+
				"the Claude Code allow list, the Codex rules file, and the workbench folder's CLAUDE.md, AGENTS.md, "+
				".watchtower/workflow.md and each other agent's instruction file (Copilot: .github/copilot-instructions.md) "+
				"with their git state (clean, changed or not_git). other_destinations: the same file under another agent's "+
				"destination; an edit with that name is measured on that agent's sessions. "+
				"context_only: a workbench file an agent also reads, with no destination: check an edit against it, it cannot be edited. "+
				"text_bytes on such a row: its text is only the start of the file, which has that many bytes.",
			func(_ context.Context, d *db.DB, b tools.Binding, a listSkillsArgs) (any, error) {
				return agentInstructions(d, deps, b, a.WorkbenchID)
			}),
		readTool[listProposalsArgs]("list_coach_proposals",
			"List the coach's proposals (open, accepted, declined, rolled back), newest first, without texts, so you never "+
				"re-propose one. Rows carry the 14-day measure (metric, baseline; verdict works, no_effect, too_little_data, "+
				"not_measured = cannot be counted, or empty while measuring; verdict_value, decided_at; measure_from: a repo_* "+
				"edit counts from the owner's commit, empty = not committed; reverts_id: a cut of that proposal), the signal it "+
				"is judged on (signal, signal_arg, signal_label; empty before coach v2) and context_baseline/context_value. "+
				"Analytics → Accepted edits dot: grey for rolled_back whatever its verdict, or no_effect; green for works, hollow ring for "+
				"not_measured, else yellow.",
			func(_ context.Context, d *db.DB, _ tools.Binding, a listProposalsArgs) (any, error) {
				return listCoachProposals(d, a)
			}),
	}
}

type listSkillsArgs struct {
	WorkbenchID int64 `json:"workbench_id,omitempty" jsonschema:"the workbench whose folder is read; omit for this workbench"`
}

type getSkillArgs struct {
	Agent       string `json:"agent" jsonschema:"the agent of a list_skills row (claude, codex, opencode, copilot…) or watchtower"`
	Name        string `json:"name" jsonschema:"the skill's folder name, from list_skills"`
	Scope       string `json:"scope,omitempty" jsonschema:"home (default) or workbench; a pack skill takes none"`
	WorkbenchID int64  `json:"workbench_id,omitempty" jsonschema:"with scope workbench: the workbench; omit for this workbench"`
}

type skillRow struct {
	Agent string `json:"agent"`
	Scope string `json:"scope"`
	Name  string `json:"name"`
	// Path is "~/…" under the home folder, relative to the workbench folder
	// for scope workbench, "" for a pack skill.
	Path         string   `json:"path"`
	Destination  string   `json:"destination,omitempty"`
	OverlayLines []string `json:"overlay_lines,omitempty"`
	Note         string   `json:"note,omitempty"`
}

type skillText struct {
	skillRow
	Text        string `json:"text"`
	BudgetRunes int    `json:"budget_runes"`
}

// listSkills is list_skills: home skills, pack skills, then the workbench
// folder's skills (when the chat has a workbench). A skills folder that
// exists but cannot be listed, a folder that is only a guess and holds no
// skill, and a workbench folder that is gone, are rows
// with a note and no name: never an empty all-clear.
func listSkills(d *db.DB, deps Deps, b tools.Binding, wbArg int64) ([]skillRow, error) {
	env, err := deps.coachEnv()
	if err != nil {
		return nil, err
	}
	kinds := skillKinds()
	claude, codex := kinds[agentkind.Claude], kinds[agentkind.Codex]
	out := []skillRow{}
	unreadable := func(k skillKind, scope, path string) {
		out = append(out, skillRow{Agent: string(k.agent), Scope: scope, Path: path, Note: unreadableSkills})
	}
	claudeTop := filepath.Join(env.Home, ".claude")
	names, ok := skillNames(claudeTop, "skills")
	if !ok {
		unreadable(claude, scopeHome, homePath(env.Home, filepath.Join(claudeTop, "skills")))
	}
	for _, name := range names {
		out = append(out, skillRow{Agent: string(claude.agent), Scope: scopeHome, Name: name,
			Path: homePath(env.Home, coach.ClaudeSkillPath(env, name)), Destination: claude.home})
	}
	// The agents whose user skills live in more than one home folder: Codex
	// (~/.agents/skills and its home's) and each module with a user skill
	// destination. A skill in two of them is loaded twice, so the coach edits
	// neither copy (ask #1202).
	type homeSkills struct {
		k          skillKind
		dirs       []string
		twoFolders string
		guess      error // dirs may not be the owner's (coach.HarnessFolder.Guess)
	}
	guesses := map[string]error{}
	for _, f := range coach.HarnessFolders(env) {
		guesses[f.Agent] = f.Guess
	}
	homes := []homeSkills{{k: codex, twoFolders: codexTwoFolders, dirs: []string{
		filepath.Join(env.Home, ".agents", "skills"), filepath.Join(codexHomeOf(env.Home, env.CodexHome), "skills")}}}
	for _, k := range moduleSkillKinds(kinds) {
		if k.home != "" {
			homes = append(homes, homeSkills{k: k, twoFolders: coach.SkillInTwoFoldersLine,
				dirs: coach.ModuleUserSkillDirs(env, string(k.agent)), guess: guesses[string(k.agent)]})
		}
	}
	for _, h := range homes {
		in := map[string][]string{}
		read := true
		for _, dir := range h.dirs {
			names, ok := skillNames(filepath.Dir(dir), filepath.Base(dir))
			if !ok {
				read = false
				unreadable(h.k, scopeHome, homePath(env.Home, dir))
			}
			for _, name := range names {
				in[name] = append(in[name], filepath.Join(dir, name, "SKILL.md"))
			}
		}
		if read && len(in) == 0 && h.guess != nil {
			// Not "no skills": the owner's real folder may be another one.
			out = append(out, skillRow{Agent: string(h.k.agent), Scope: scopeHome, Note: h.guess.Error()})
		}
		for _, name := range slices.Sorted(maps.Keys(in)) {
			row := skillRow{Agent: string(h.k.agent), Scope: scopeHome, Name: name, Destination: h.k.home}
			if len(in[name]) > 1 {
				row.Destination, row.Note = "", h.twoFolders
				if _, err := coach.ReadText(d, env, h.k.home, 0, "", name); err != nil {
					row.Note = err.Error() // the coach's sentence (Codex's names its real home)
				}
			}
			for _, p := range in[name] {
				row.Path = homePath(env.Home, p)
				out = append(out, row)
			}
		}
	}
	overlays, err := d.AllSkillPackOverlays()
	if err != nil {
		return nil, err
	}
	for _, name := range devpack.PackSkillNames() {
		out = append(out, skillRow{Agent: agentWatchtower, Scope: scopePack, Name: name,
			Destination: coach.DestPackOverlay, OverlayLines: overlays[name]})
	}
	if wbArg == 0 && b.WorkbenchID == 0 {
		return out, nil
	}
	wb, err := workbenchOf(d, b, wbArg)
	if err != nil {
		return nil, err
	}
	folder, err := folderOf(d, wb)
	if err != nil {
		return nil, err
	}
	for _, k := range append([]skillKind{claude, codex}, moduleSkillKinds(kinds)...) {
		if k.repo == "" {
			continue
		}
		sub := filepath.FromSlash(k.repoSkills)
		if fi, err := os.Lstat(folder); err != nil || !fi.IsDir() {
			out = append(out, skillRow{Agent: string(k.agent), Scope: scopeWorkbench, Path: filepath.ToSlash(sub),
				Note: repoFolderGone})
			continue
		}
		names, ok := skillNames(folder, sub)
		if !ok {
			unreadable(k, scopeWorkbench, filepath.ToSlash(sub))
		}
		for _, name := range names {
			// name passed skillNames' name check, so the path exists.
			rel, _ := coach.RepoRelPath(k.repo, name)
			out = append(out, skillRow{Agent: string(k.agent), Scope: scopeWorkbench, Name: name, Path: rel, Destination: k.repo})
		}
	}
	return out, nil
}

// skillNames is the skill folders in root/sub, sorted: valid skill names that
// are real folders (never a symlink) holding a SKILL.md entry, minus
// Watchtower's pack skills (listed once, as the pack). root itself may be a
// symlink (a dotfiles home, D71); no folder of sub may be. A missing folder
// is no skills; ok is false when a folder exists but cannot be listed.
func skillNames(root, sub string) (names []string, ok bool) {
	cur := root
	for i, part := range append([]string{""}, strings.Split(sub, string(filepath.Separator))...) {
		var fi os.FileInfo
		var err error
		if i == 0 {
			fi, err = os.Stat(root)
		} else {
			cur = filepath.Join(cur, part)
			fi, err = os.Lstat(cur)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil, true
		}
		if err != nil || !fi.IsDir() {
			return nil, false
		}
	}
	entries, err := os.ReadDir(cur)
	if err != nil {
		return nil, false
	}
	pack := devpack.PackSkillNames()
	for _, e := range entries {
		name := e.Name()
		// RepoRelPath accepts exactly the coach's skill names.
		if _, valid := coach.RepoRelPath(coach.DestRepoClaudeSkill, name); !valid || !e.IsDir() || slices.Contains(pack, name) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(cur, name, "SKILL.md")); err == nil {
			names = append(names, name)
		}
	}
	return names, true
}

// getSkill is get_skill.
func getSkill(d *db.DB, deps Deps, b tools.Binding, a getSkillArgs) (*skillText, error) {
	if a.Scope == "" {
		a.Scope = scopeHome
	}
	switch {
	case a.Agent != agentWatchtower && !agentkind.IsAgent(a.Agent):
		return nil, &tools.ValidationError{Msg: fmt.Sprintf("invalid agent %q: must be %s or watchtower", a.Agent, agentNames())}
	case a.Scope != scopeHome && a.Scope != scopeWorkbench && a.Scope != scopePack:
		return nil, &tools.ValidationError{Msg: fmt.Sprintf("invalid scope %q: must be home, workbench or (agent watchtower) pack", a.Scope)}
	}
	if _, ok := coach.RepoRelPath(coach.DestRepoClaudeSkill, a.Name); !ok {
		return nil, &tools.ValidationError{Msg: fmt.Sprintf("%q is not a skill name", a.Name)}
	}
	if a.Agent == agentWatchtower {
		if a.Scope == scopeWorkbench {
			return nil, &tools.ValidationError{Msg: "a pack skill has no workbench copy to read: read it without a scope"}
		}
		return packSkill(d, a.Name)
	}
	if a.Scope == scopePack {
		return nil, &tools.ValidationError{Msg: "scope pack is for agent watchtower"}
	}
	if slices.Contains(devpack.PackSkillNames(), a.Name) {
		return nil, &tools.ValidationError{Msg: a.Name + " is a Watchtower pack skill: read it with agent watchtower"}
	}
	k, ok := skillKinds()[agentkind.Kind(a.Agent)]
	if !ok {
		return nil, &tools.ValidationError{Msg: fmt.Sprintf("agent %s has no skill folders", a.Agent)}
	}
	if (a.Scope == scopeWorkbench && k.repo == "") || (a.Scope == scopeHome && k.home == "") {
		return nil, &tools.ValidationError{Msg: fmt.Sprintf("agent %s has no %s skills", a.Agent, a.Scope)}
	}
	env, err := deps.coachEnv()
	if err != nil {
		return nil, err
	}
	row := skillRow{Agent: a.Agent, Scope: a.Scope, Name: a.Name, Destination: k.home}
	var wb int64
	if a.Scope == scopeWorkbench {
		if wb, err = workbenchOf(d, b, a.WorkbenchID); err != nil {
			return nil, err
		}
		row.Destination = k.repo
		row.Path, _ = coach.RepoRelPath(k.repo, a.Name) // the name passed the skill-name check above
	} else {
		row.Path = homeSkillPath(env, k, a.Name)
	}
	cur, err := coach.ReadText(d, env, row.Destination, wb, "", a.Name)
	if err != nil {
		return nil, &tools.ValidationError{Msg: fmt.Sprintf("skill %s cannot be read: %v", a.Name, err), Err: err}
	}
	return &skillText{skillRow: row, Text: cur.Text, BudgetRunes: cur.Budget}, nil
}

// homeSkillPath is the path a home skill's row shows: the Claude skill's, the
// one Codex copy or the one module copy ("" when the skill is in none or two
// of its folders: the read says which).
func homeSkillPath(env coach.Env, k skillKind, name string) string {
	if k.module {
		if p, ok := coach.ModuleSkillPath(env, string(k.agent), name); ok {
			return homePath(env.Home, p)
		}
		return ""
	}
	if k.home == coach.DestCodexSkillUser {
		if p, ok := coach.CodexSkillPath(env, name); ok {
			return homePath(env.Home, p)
		}
		return ""
	}
	return homePath(env.Home, coach.ClaudeSkillPath(env, name))
}

// agentNames lists the agents for an error: "claude, codex, …".
func agentNames() string {
	var names []string
	for _, k := range agentkind.All() {
		names = append(names, string(k))
	}
	return strings.Join(names, ", ")
}

// packSkill is a pack skill as an install renders it: the shipped text with
// the owner's overlay block; the budget is the overlay's.
func packSkill(d *db.DB, name string) (*skillText, error) {
	var content string
	wbName, wbBody := devpack.WorkbenchSkill()
	flowName, flowBody := devpack.FlowSkill()
	switch name {
	case wbName:
		content = string(wbBody)
	case flowName:
		content = string(flowBody)
	default:
		for _, s := range devpack.Skills() {
			if s.Name == name {
				content = s.Content
			}
		}
	}
	if content == "" {
		return nil, &tools.ValidationError{Msg: name + " is not a Watchtower pack skill"}
	}
	rows, err := d.ListSkillPackOverlays(name)
	if err != nil {
		return nil, err
	}
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		lines = append(lines, r.Text)
	}
	return &skillText{
		skillRow: skillRow{Agent: agentWatchtower, Scope: scopePack, Name: name, Destination: coach.DestPackOverlay, OverlayLines: lines},
		Text:     devpack.Render(devpack.Skill{Name: name, Content: content}, lines).Content,
		// The overlay is the only text an edit reaches.
		BudgetRunes: coach.BudgetOf(coach.DestPackOverlay, ""),
	}, nil
}

type instructionRow struct {
	// Destination is empty for a context-only row.
	Destination string `json:"destination,omitempty"`
	// ContextOnly marks a workbench file an agent reads and nothing here
	// edits: it has no destination, budget or git state.
	ContextOnly bool `json:"context_only,omitempty"`
	// OtherDestinations are other agents' names of the same file
	// (coach.SameText): an edit is measured on the sessions of its
	// destination's agent.
	OtherDestinations []string `json:"other_destinations,omitempty"`
	// Path is "~/…" under the home folder, relative to the workbench folder
	// for the workbench's files.
	Path string `json:"path"`
	// Exists is left out when nobody knows: the file is not in a folder that
	// is only a guess (Error says so).
	Exists *bool  `json:"exists,omitempty"`
	Text   string `json:"text"`
	// TextBytes is the whole file's size when Text is only its start (a
	// long context-only file); 0 otherwise.
	TextBytes   int `json:"text_bytes,omitempty"`
	BudgetRunes int `json:"budget_runes"`
	// Git is the workbench file's git state: clean, changed or not_git;
	// empty for the home files.
	Git string `json:"git,omitempty"`
	// Error is why an existing file was not read (a symlink, too large, not
	// text) — it never names a folder.
	Error string `json:"error,omitempty"`
}

const (
	gitClean   = "clean"
	gitChanged = "changed"
	gitNotGit  = "not_git"
)

// agentInstructions is get_agent_instructions: the four home texts, the
// owner's instruction file of each harness file agent whose config folder
// exists (or is only a guess), then the workbench folder's three, the other
// agents' own and the context-only ones (when the chat has a workbench).
func agentInstructions(d *db.DB, deps Deps, b tools.Binding, wbArg int64) ([]instructionRow, error) {
	env, err := deps.coachEnv()
	if err != nil {
		return nil, err
	}
	codexHome := codexHomeOf(env.Home, env.CodexHome)
	out := []instructionRow{}
	home := []struct{ dest, path string }{
		{coach.DestClaudeMDUser, filepath.Join(env.Home, ".claude", "CLAUDE.md")},
		{coach.DestCodexAgentsMDUser, filepath.Join(codexHome, "AGENTS.md")},
		{coach.DestSettingsAllow, filepath.Join(env.Home, ".claude", "settings.json")},
		{coach.DestCodexRulesAllow, filepath.Join(codexHome, "rules", "default.rules")},
	}
	for _, f := range coach.HarnessFolders(env) {
		if _, err := os.Stat(f.User); errors.Is(err, fs.ErrNotExist) && f.Guess == nil {
			continue // the agent is not in use here
		}
		home = append(home, struct{ dest, path string }{f.InstructionsUser, filepath.Join(f.User, f.InstructionsFile)})
	}
	for _, h := range home {
		row := instructionRow{Destination: h.dest, Path: homePath(env.Home, h.path)}
		readInto(&row, h.path, func() (coach.CurrentText, error) { return coach.ReadText(d, env, h.dest, 0, "", "") })
		out = append(out, row)
	}
	if wbArg == 0 && b.WorkbenchID == 0 {
		return out, nil
	}
	wb, err := workbenchOf(d, b, wbArg)
	if err != nil {
		return nil, err
	}
	if env.RepoState == nil {
		return nil, errors.New("the git state reader is not wired")
	}
	folder, err := folderOf(d, wb)
	if err != nil {
		return nil, err
	}
	gone := false
	if fi, err := os.Lstat(folder); err != nil || !fi.IsDir() {
		gone = true
	}
	for _, dest := range append([]string{coach.DestRepoClaudeMD, coach.DestRepoAgentsMD, coach.DestRepoWorkflow},
		coach.ModuleInstructionDests()...) {
		rel, _ := coach.RepoRelPath(dest, "")
		row := instructionRow{Destination: dest, OtherDestinations: coach.SameText(dest), Path: rel}
		if gone {
			row.Error = repoFolderGone
			out = append(out, row)
			continue
		}
		readInto(&row, filepath.Join(folder, filepath.FromSlash(rel)),
			func() (coach.CurrentText, error) { return coach.ReadText(d, env, dest, wb, "", "") })
		if row.Error == "" {
			st, err := env.RepoState(folder, rel)
			switch {
			case err != nil:
				// git's own words may name folders (FILES-01).
				row.Error = "the git state of " + rel + " could not be read"
			case !st.Git:
				row.Git = gitNotGit
			case st.Dirty:
				row.Git = gitChanged
			default:
				row.Git = gitClean
			}
		}
		out = append(out, row)
	}
	if gone {
		return out, nil
	}
	for _, c := range coach.ContextFiles(folder) {
		exists := true
		row := instructionRow{ContextOnly: true, Path: c.Path, Exists: &exists, Text: c.Text}
		if c.Err != nil {
			row.Error = c.Err.Error()
		}
		out = append(out, row)
	}
	return out, shortenContext(out)
}

// maxContextText is the most of a context-only file's text a row carries.
const maxContextText = 32 << 10

// shortenContext cuts the texts of the context-only rows to maxContextText,
// and further while the whole answer is over READ-01's cap: they are there to
// check an edit against, and must not cost the answer its other rows.
func shortenContext(rows []instructionRow) error {
	for limit := maxContextText; ; limit /= 2 {
		cut := false
		for i := range rows {
			r := &rows[i]
			if !r.ContextOnly || len(r.Text) <= limit {
				continue
			}
			if r.TextBytes == 0 {
				r.TextBytes = len(r.Text)
			}
			end := limit
			for end > 0 && !utf8.RuneStart(r.Text[end]) {
				end--
			}
			r.Text, cut = r.Text[:end], true
		}
		if !cut && limit < maxContextText && limit > 0 {
			continue // the texts are shorter than this limit already
		}
		raw, err := json.Marshal(rows)
		if err != nil {
			return fmt.Errorf("measuring the instructions: %w", err)
		}
		if len(raw) <= tools.MaxReadResultBytes || limit == 0 {
			return nil
		}
	}
}

// readInto fills row from the file at path: a file the coach's reader calls
// missing (the rules file, workflow.md) is an empty text with the budget of
// an empty text, as AGENTS.md and CLAUDE.md read when absent; a refused read
// (a symlink anywhere below the root, too large, not text) carries the reason, and one from a guessed folder does not say absent.
func readInto(row *instructionRow, path string, read func() (coach.CurrentText, error)) {
	_, err := os.Lstat(path)
	exists := !errors.Is(err, fs.ErrNotExist)
	row.Exists = &exists
	cur, err := read()
	switch {
	case err == nil:
		row.Text, row.BudgetRunes = cur.Text, cur.Budget
	case coach.IsMissing(err):
		exists, row.BudgetRunes = false, coach.BudgetOf(row.Destination, "")
	default:
		row.Error = err.Error()
		if coach.IsFolderUnknown(err) {
			row.Exists = nil
		}
	}
}

type proposalRow struct {
	ID          int64  `json:"id"`
	Status      string `json:"status"`
	Origin      string `json:"origin"`
	Destination string `json:"destination"`
	Skill       string `json:"skill,omitempty"`
	PromptID    string `json:"prompt_id,omitempty"`
	WorkbenchID int64  `json:"workbench_id,omitempty"`
	Title       string `json:"title"`
	Why         string `json:"why"`
	Metric      string `json:"metric"`
	RevertsID   int64  `json:"reverts_id,omitempty"`
	// The 14-day measure (times RFC 3339 UTC, "" = not yet).
	DecidedAt    string   `json:"decided_at,omitempty"`
	MeasureFrom  string   `json:"measure_from,omitempty"`
	Baseline     *float64 `json:"baseline,omitempty"`
	Verdict      string   `json:"verdict"`
	VerdictValue *float64 `json:"verdict_value,omitempty"`
	VerdictAt    string   `json:"verdict_at,omitempty"`
	// The signal the edit is judged on ("" on a pre-v2 row) and its context.
	Signal          string   `json:"signal"`
	SignalArg       string   `json:"signal_arg"`
	SignalLabel     string   `json:"signal_label"`
	ContextBaseline *float64 `json:"context_baseline"`
	ContextValue    *float64 `json:"context_value"`
	// The texts come only with id: a listing of skill-sized texts would pass
	// the read cap (tools.MaxReadResultBytes) after a few proposals.
	BeforeText *string `json:"before_text,omitempty"`
	AfterText  *string `json:"after_text,omitempty"`
}

type listProposalsArgs struct {
	ID          int64  `json:"id,omitempty" jsonschema:"one proposal, with its before and after texts"`
	Destination string `json:"destination,omitempty" jsonschema:"only proposals for this destination"`
	Skill       string `json:"skill,omitempty" jsonschema:"only proposals for this skill"`
	Limit       int    `json:"limit,omitempty" jsonschema:"most rows to return; default 50, at most 100"`
}

const (
	proposalsDefaultLimit = 50
	proposalsMaxLimit     = 100 // rows carry why (≤ 600 runes): 100 stay well under the read cap
)

// listCoachProposals is list_coach_proposals: every status, newest first,
// without texts; with id, that one proposal with its texts.
func listCoachProposals(d *db.DB, a listProposalsArgs) ([]proposalRow, error) {
	if a.ID != 0 {
		p, err := d.GetCoachProposal(a.ID)
		if err != nil {
			return nil, err
		}
		r := proposalRowOf(p)
		r.BeforeText, r.AfterText = &p.BeforeText, &p.AfterText
		return []proposalRow{r}, nil
	}
	limit := a.Limit
	switch {
	case limit <= 0:
		limit = proposalsDefaultLimit
	case limit > proposalsMaxLimit:
		limit = proposalsMaxLimit
	}
	ps, err := d.ListCoachProposals()
	if err != nil {
		return nil, err
	}
	out := make([]proposalRow, 0, min(len(ps), limit))
	for _, p := range ps {
		if (a.Destination != "" && p.Destination != a.Destination) || (a.Skill != "" && p.Skill != a.Skill) {
			continue
		}
		if len(out) == limit {
			break
		}
		out = append(out, proposalRowOf(p))
	}
	return out, nil
}

func proposalRowOf(p db.CoachProposal) proposalRow {
	return proposalRow{ID: p.ID, Status: p.Status, Origin: p.Origin, Destination: p.Destination,
		Skill: p.Skill, PromptID: p.PromptID, WorkbenchID: p.WorkbenchID, Title: p.Title, Why: p.Why,
		Metric: p.Metric, RevertsID: p.RevertsID, DecidedAt: rfc3339(p.DecidedAt), MeasureFrom: rfc3339(p.MeasureFrom),
		Baseline: p.Baseline, Verdict: p.Verdict, VerdictValue: p.VerdictValue, VerdictAt: rfc3339(p.VerdictAt),
		Signal: p.Signal, SignalArg: p.SignalArg, SignalLabel: signalLabel(p.Signal, p.SignalArg),
		ContextBaseline: p.ContextBaseline, ContextValue: p.ContextValue}
}

// signalLabel is the display name of a signal, "" on a pre-v2 row.
func signalLabel(id, arg string) string {
	if id == "" {
		return ""
	}
	return agentreport.SignalLabel(id, arg)
}

// rfc3339 is t in UTC, "" for the zero time.
func rfc3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// folderOf is the workbench's own folder (projects.folder_path).
func folderOf(d *db.DB, wb int64) (string, error) {
	w, err := d.GetWorkbench(wb)
	if err != nil {
		return "", err
	}
	return w.FolderPath, nil
}

// codexHomeOf is Codex's home: codexHome when set, else <home>/.codex (the
// coach's own rule).
func codexHomeOf(home, codexHome string) string {
	if codexHome != "" {
		return codexHome
	}
	return filepath.Join(home, ".codex")
}

// homePath shows p as "~/…" when it is under home, else as it is (a
// $CODEX_HOME elsewhere).
func homePath(home, p string) string {
	if rel, err := filepath.Rel(home, p); err == nil && rel != "." && rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "~/" + filepath.ToSlash(rel)
	}
	return p
}
