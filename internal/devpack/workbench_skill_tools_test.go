package devpack_test

import (
	"regexp"
	"strings"
	"testing"

	"watchtower/internal/devpack"
	"watchtower/internal/tools"
)

// Spec 2026-10-02 §4.3: the shipped skill speaks only the new vocabulary —
// its name, the MCP prefix, the tools — and every tool its Tools section
// names exists on a workbench session.
func TestWorkbenchSkill_NamesOnlyCurrentToolsAndServer(t *testing.T) {
	name, body := devpack.WorkbenchSkill()
	content := string(body)
	if name != "watchtower-workbench" || !strings.Contains(content, "\nname: watchtower-workbench\n") {
		t.Fatalf("the skill must be named watchtower-workbench, got %q", name)
	}
	if !strings.Contains(content, "`mcp__watchtower-workbench__<tool>`") {
		t.Fatalf("the skill must name the mcp__watchtower-workbench__ prefix")
	}
	// Spec 2026-12-17: the retired names stay out of the guide too.
	delivered := devpack.DeliveredWorkbenchSkill()
	for _, old := range []string{"mcp__watchtower-project__", "watchtower-project", "project_scope"} {
		if strings.Contains(delivered, old) {
			t.Errorf("the skill still says %q", old)
		}
	}
	for _, old := range []string{"project_info", "project_board", "update_project", "add_project_source", "remove_project_source"} {
		if tools.CanonicalToolName(old) == old {
			t.Fatalf("%s is not a pre-rename workbench tool name", old)
		}
		if strings.Contains(delivered, old) {
			t.Errorf("the skill still names the old tool %s", old)
		}
	}

	// Spec 2026-12-17: the body's Tools section keeps one line per tool and
	// the guide's Tool reference keeps the full entries; both must list
	// exactly the tools a session has.
	session, workbench := workbenchSessionTools()
	toolsSection := content[strings.Index(content, "## Tools"):strings.Index(content, "## Sections on demand")]
	for where, section := range map[string]string{"Tools": toolsSection, "Tool reference": devpack.ToolReference(t)} {
		named := skillToolsSectionNames(section)
		for tool := range named {
			if !session[tool] {
				t.Errorf("the skill's %s section names %s, which a workbench session does not list", where, tool)
			}
		}
		for tool := range workbench {
			// Spec 2026-12-13-worktree-cleanup-settings §4.4: the skill is not
			// edited for set_cache_folder; its description teaches it. The one
			// named exception: every other workbench tool must be listed.
			if tool == tools.SetCacheFolderTool {
				continue
			}
			if !named[tool] {
				t.Errorf("the skill's %s section never lists the workbench tool %s", where, tool)
			}
		}
	}
}

// workbenchSessionTools returns every tool a workbench session lists and,
// of those, the workbench's own.
func workbenchSessionTools() (session, workbench map[string]bool) {
	session, workbench = map[string]bool{}, map[string]bool{}
	for _, tool := range tools.WorkbenchTools(tools.WorkbenchDeps{}) {
		session[tool.Name], workbench[tool.Name] = true, true
	}
	for _, tool := range tools.ReadTools() {
		session[tool.Name] = true
	}
	// The read tools every `watchtower mcp` server mounts on top
	// (internal/mcp/server.go); load_skill is how the skill's sections on
	// demand are read (spec 2026-12-17).
	for _, tool := range tools.DependentReadTools(tools.ReadDeps{}) {
		session[tool.Name] = true
	}
	return session, workbench
}

// skillToolsSectionNames returns every tool a tool-list section lists (an
// entry may name several, separated by " / ").
func skillToolsSectionNames(section string) map[string]bool {
	entry := regexp.MustCompile("(?m)^- (`[a-z_]+`(?: / `[a-z_]+`)*) —")
	named := map[string]bool{}
	for _, m := range entry.FindAllStringSubmatch(section, -1) {
		for tok := range strings.SplitSeq(m[1], " / ") {
			named[strings.Trim(tok, "`")] = true
		}
	}
	return named
}

// Spec 2026-10-08: the Desktop starts a group's session with "Work on group
// #<id>"; the skill must say what that means, and keep the task wording.
// The wording is TerminalLaunch.workOnGroupPrompt / workOnTargetPrompt in
// WatchtowerDesktop/Sources/WatchtowerCore/Services/TerminalLaunch.swift.
func TestWorkbenchSkill_ExplainsBothWorkOnPrompts(t *testing.T) {
	_, body := devpack.WorkbenchSkill()
	content := string(body)
	for _, want := range []string{"## Working a target", "`Work on target #<id>`", "`Work on group #<id>`"} {
		if !strings.Contains(content, want) {
			t.Errorf("the core skill must contain %q", want)
		}
	}
	_, flowBody := devpack.FlowSkill()
	flow := string(flowBody)
	for _, want := range []string{"## Working a group", "`Work on group #<id>`"} {
		if !strings.Contains(flow, want) {
			t.Errorf("the preset must contain %q", want)
		}
	}
	// Review 2026-10-08: the skip rule covers both the plan path and the
	// board-order path, so it comes before either.
	skip := strings.Index(flow, "skip a leaf that is `blocked`")
	plan := strings.Index(flow, "If the intent names a plan")
	if skip < 0 || plan < 0 || skip > plan {
		t.Error("the group section must state the skip rule before the plan and board-order paths")
	}
}

// Spec 2026-10-12 §6.5: one skill serves Claude Code and Codex, so it names
// the tool prefix each agent shows, both ask-the-user tools the guard blocks,
// and no agent-specific pasted-image path. The text change shipped as pack v7
// (the pack marker is checked by TestWorkbenchSkill_TeachesFinishingASession).
func TestSkillText_NamesBothToolSpellings(t *testing.T) {
	content := devpack.DeliveredWorkbenchSkill() // the pasted-image line is in Images (spec 2026-12-17)
	for _, want := range []string{
		"Claude Code shows them as `mcp__watchtower-workbench__<tool>`, Codex as `mcp__watchtower_workbench__<tool>`",
		"`AskUserQuestion` tool is blocked here, and so is Codex's `request_user_input`",
		"the path your agent shows for a pasted image",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("the skill never says %q", want)
		}
	}
	if strings.Contains(content, "Claude Code shows for a pasted image") {
		t.Error("the pasted-image line still names Claude Code only")
	}
}
