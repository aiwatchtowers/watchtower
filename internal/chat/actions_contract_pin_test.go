package chat

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The actions contract is a Go↔Swift dual path (spec §4.1 item 4): Go owns
// the main chat's prompt, Swift's AgentToolsContract still feeds the target
// chat. Both sides compare against the SAME fixture files, so an edit to one
// copy without the other fails on the side that drifted. `-update` rewrites
// the four fixtures from Go.
func TestActionsContract_MatchesSharedFixtures(t *testing.T) {
	if *updateGolden {
		for _, surface := range []string{"main", "target", "automation_editor", "inbox_tuning"} {
			require.NoError(t, os.WriteFile("testdata/actions_contract_"+surface+".txt",
				[]byte(ActionsContract(surface)+"\n"), 0o600))
		}
	}
	for _, surface := range []string{"main", "target", "automation_editor"} {
		raw, err := os.ReadFile("testdata/actions_contract_" + surface + ".txt")
		require.NoError(t, err)
		want := strings.TrimSuffix(string(raw), "\n")
		assert.Equal(t, want, ActionsContract(surface), surface)
	}
	assert.Empty(t, ActionsContract("meeting"), "a draft-only surface gets no actions contract (AGENT-04)")
	assert.Empty(t, ActionsContract("watchman"), "internal/watchmangoal composes that chat's rules")
}

func TestActionsContract_ListsEveryWriteToolOfTheSurface(t *testing.T) {
	main := ActionsContract("main")
	for _, tool := range []string{"create_target", "create_jira_issue", "connect_jira_board", "add_jira_comment",
		"transition_jira_issue", "assign_jira_issue", "update_jira_issue", "edit_confluence_page", "create_track", "dismiss_tracks", "create_idea", "remind_me",
		"send_slack_message", "save_automation"} {
		assert.Contains(t, main, "- "+tool+" — ", tool)
	}
	// Linear writes (spec 2026-10-18 §6.2): both surfaces, with the
	// teams-first rule.
	for _, block := range []string{main, ActionsContract("target")} {
		for _, tool := range []string{"create_linear_issue", "add_linear_comment", "transition_linear_issue",
			"assign_linear_issue", "update_linear_issue"} {
			assert.Contains(t, block, "- "+tool+" — ", tool)
		}
		assert.Contains(t, block, "call list_linear_teams FIRST")
	}
	// The target chat has main's whole set (spec 2026-12-03 §1; ask #2094
	// lifted TGT-BRIEF-01 axis 3's narrowing): the same tools and rules,
	// then its block-grammar line.
	target := ActionsContract("target")
	assert.Equal(t, namedTools(main), namedTools(target))
	// Slack send (#166): the style rule rides with the tool.
	assert.Contains(t, main, "call get_writing_style FIRST")
	assert.Contains(t, target, "call get_writing_style FIRST")
	assert.Contains(t, target, "watchtower-action")
	assert.Contains(t, target, "Anything else the owner asks for — another task, a Jira or Linear issue, a Slack message, a track or an idea — goes through the write tools above")
	assert.NotContains(t, target, "Never create other Watchtower tasks from here")
	// Confluence page editing (spec 2026-09-30 §5): both surfaces carry the
	// write tool and the read-first / markers / base_version rule.
	for _, block := range []string{main, target} {
		assert.Contains(t, block, "- edit_confluence_page — ")
		assert.Contains(t, block, "read it with get_confluence_page first")
		assert.Contains(t, block, "pass its version as base_version")
		assert.Contains(t, block, "Prefer replace_text for a small edit")
		assert.Contains(t, block, "Keep every ⟦…⟧ marker you do not mean to delete, verbatim")
		assert.Contains(t, block, `After a "page changed" error, read the page again`)
	}
	// Personal target tools (#4308): one line on every full chat; only the
	// target chat keeps its own task out of them.
	const personalLine = "- create_personal_targets, update_personal_target, delete_personal_target — reorganise the owner's tasks."
	const coexistence = "Never use create_personal_targets, update_personal_target or delete_personal_target for them, and never propose one change both ways."
	for _, s := range []string{"main", "target", "automation_editor", "inbox_tuning"} {
		assert.Contains(t, ActionsContract(s), personalLine, s)
		assert.Equal(t, s == "target", strings.Contains(ActionsContract(s), coexistence), s)
	}
}

// namedTools is the tool names a contract block lists ("- name — …" lines).
func namedTools(block string) []string {
	var named []string
	for line := range strings.SplitSeq(block, "\n") {
		if name, _, ok := strings.Cut(strings.TrimPrefix(line, "- "), " — "); ok && strings.HasPrefix(line, "- ") {
			named = append(named, name)
		}
	}
	return named
}

// toolLine is the "- <name> — …" line a contract block lists for one tool.
func toolLine(t *testing.T, block, name string) string {
	t.Helper()
	for line := range strings.SplitSeq(block, "\n") {
		if strings.HasPrefix(line, "- "+name+" — ") {
			return line
		}
	}
	t.Fatalf("no %s line in the block", name)
	return ""
}

// The editor chat names main's write tools plus the authoring pair (spec
// 2026-12-03-chat-workbench-parity-design §1, D1; asks #2068, #2078) and
// keeps the draft-first rule; the target block lists save_automation with
// main's set but not the editor's draft_automation line.
func TestActionsContract_AutomationEditorNamesMainWritesAndDraftSave(t *testing.T) {
	block := ActionsContract("automation_editor")
	named := namedTools(block)
	assert.Subset(t, named, namedTools(ActionsContract("main")), "every main write tool is named on automation_editor")
	assert.Subset(t, named, []string{"draft_automation", "save_automation"})
	assert.Len(t, named, len(namedTools(ActionsContract("main")))+1, "main's tools plus draft_automation, nothing else")
	assert.Contains(t, block, "draft and dry-run first; Save is the owner's Approve on the card")
	assert.Contains(t, block, "call get_writing_style FIRST", "the Slack rule rides with send_slack_message")
	assert.NotContains(t, block, "watchtower-action", "the block grammar is the target chat's")
	target := ActionsContract("target")
	assert.NotContains(t, target, "- draft_automation — ")
	assert.Contains(t, target, "- save_automation — ")
}

// The inbox Tune chat's block (spec 2026-11-28-inbox-redesign-design §4) is
// pinned to its own fixture, which Swift's AgentToolsContract reads too. It
// names draft_automation, save_automation and propose_inbox_route first (C17:
// a save needs a draft and its dry run), then main's write tools (spec
// 2026-12-03 §1, asks #2068, #2078), and names its reads list_automation_runs
// included. Its own Inbox changes never run before Approve (P8); main's
// tools may be pre-approved there as on main.
func TestActionsContract_InboxTuningGolden(t *testing.T) {
	raw, err := os.ReadFile("testdata/actions_contract_inbox_tuning.txt")
	require.NoError(t, err)
	block := ActionsContract("inbox_tuning")
	assert.Equal(t, strings.TrimSuffix(string(raw), "\n"), block)

	named := namedTools(block)
	assert.Equal(t, []string{"draft_automation", "save_automation", "propose_inbox_route"}, named[:3])
	assert.Subset(t, named, namedTools(ActionsContract("main")), "every main write tool is named on inbox_tuning")
	assert.Len(t, named, len(namedTools(ActionsContract("main")))+2, "main's tools plus draft_automation and propose_inbox_route")
	for _, read := range []string{"inbox_overview", "inbox_presses", "list_automations", "get_automation",
		"list_automation_runs", "list_inbox_folders"} {
		assert.Contains(t, block, read)
	}
	assert.Contains(t, block, "call draft_automation")
	// FOLDER-02: a whole-automation move is a route proposal, the recipe
	// folder only a per-card override, the Needs approval built-in fixed.
	assert.Contains(t, block, "is a route move, not a recipe edit: propose it with propose_inbox_route")
	assert.Contains(t, block, "leaves the card following the automation's route")
	assert.Contains(t, block, "the Needs approval built-in: its route is fixed")
	assert.NotContains(t, block, "You cannot propose one here yet")
	assert.Contains(t, block, "an Inbox route waits for the owner to approve the route",
		"its own Inbox tools are no trust place (P8); the words fit the Mac and the iPhone alike")
	assert.NotContains(t, block, "Accept", "the iPhone's card has no Accept: name no device's control")
	assert.Contains(t, block, "A recipe save waits until the owner presses Open Draft on its card",
		"a pending save has no Approve: the card's press is Open Draft")
	save := toolLine(t, block, "save_automation")
	assert.Contains(t, save, "the owner opens the draft from its card on the Mac and saves it in the automation editor there",
		"the iPhone only notes Open Draft — on your Mac")
	for _, press := range []string{"Approve on the card", "Approve on its card"} {
		assert.NotContains(t, save, press, "Tune's save card has no Approve: its press is Open Draft")
	}
	for _, other := range []string{"watchtower-action", "propose_tuning_edit"} {
		assert.NotContains(t, block, other)
	}
}

// The browser cards are write tools of the chat surfaces that only Watchtower
// files (tools.Tool.OwnerCard): no contract block names them, or the model
// would propose a grant itself. Swift's twin is
// AgentToolsContractTests.testContractPinBrowserCardsAreNotProposable.
func TestActionsContractPin_BrowserCardsAreNotProposable(t *testing.T) {
	raw, err := os.ReadFile("../agentbrowser/testdata/chat_cards.json")
	require.NoError(t, err)
	var cards struct {
		Tools []string `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(raw, &cards))
	require.Equal(t, []string{"browser_grant", "browser_signin"}, cards.Tools)
	for _, surface := range []string{"main", "target", "automation_editor", "inbox_tuning"} {
		for _, tool := range cards.Tools {
			assert.NotContains(t, ActionsContract(surface), tool, surface)
		}
	}
}
