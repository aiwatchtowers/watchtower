package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/workbenchmethod"
)

// TestProj13_ModeTable is spec 2026-10-15 §7.1: what each ask guard mode and
// the finish check change against the Part 4.5 table (strict with the finish
// check on is decideStop itself, guarded by the existing PROJ-13 tests).
func TestProj13_ModeTable(t *testing.T) {
	chat := &askGuardVerdict{Request: askRequestChat, Question: "Q?"}
	full := &askGuardVerdict{Request: askRequestFull}
	done := &askGuardVerdict{Request: askRequestNone, CompleteUnreported: true}
	chatDone := &askGuardVerdict{Request: askRequestChat, Question: "Q?", CompleteUnreported: true}
	covered := &askGuardVerdict{Request: askRequestFull, NamesAsk: true}
	present := askGuardResolution{Matched: true, Recordable: true, Present: true}
	away := askGuardResolution{Matched: true, Recordable: true}
	outside := askGuardResolution{}
	strictNoFinish := askGuardModes{askGuard: workbenchmethod.AskGuardStrict}
	soft := askGuardModes{askGuard: workbenchmethod.AskGuardSoft, finishCheck: true}
	softNoFinish := askGuardModes{askGuard: workbenchmethod.AskGuardSoft}
	off := askGuardModes{askGuard: workbenchmethod.AskGuardOff, finishCheck: true}
	offNoFinish := askGuardModes{askGuard: workbenchmethod.AskGuardOff}
	for _, tc := range []struct {
		name   string
		m      askGuardModes
		active bool
		v      *askGuardVerdict
		r      askGuardResolution
		want   stopDecision
	}{
		{"strict, finish off: an away chat is still sent back", strictNoFinish, false, chat, away, stopDecision{Reason: askGuardReasonAway, Clear: true}},
		{"strict, finish off: a full request is still sent back", strictNoFinish, false, full, present, stopDecision{Reason: askGuardReasonFull, Clear: true}},
		{"strict, finish off: complete work passes", strictNoFinish, false, done, present, stopDecision{Clear: true}},
		{"strict, finish off: a present chat is recorded", strictNoFinish, false, chat, present, stopDecision{Record: true}},
		{"soft: an away chat is recorded", soft, false, chat, away, stopDecision{Record: true}},
		{"soft: a present chat is recorded", soft, false, chat, present, stopDecision{Record: true}},
		{"soft: a full request is recorded as full", soft, false, full, away, stopDecision{Record: true, Full: true}},
		{"soft: the named ask covers itself", soft, false, covered, away, stopDecision{Clear: true}},
		{"soft: outside a Desktop row there is nothing to record", soft, false, chat, outside, stopDecision{Clear: true}},
		{"soft: complete work is sent back by the finish check", soft, false, done, away, stopDecision{Reason: askGuardReasonFinish, Clear: true}},
		{"soft: complete work with a question", soft, false, chatDone, away, stopDecision{Reason: askGuardReasonFinishAsk, Clear: true}},
		{"soft, finish off: complete work passes", softNoFinish, false, done, away, stopDecision{Clear: true}},
		{"soft, finish off: a full request is recorded", softNoFinish, false, full, away, stopDecision{Record: true, Full: true}},
		{"soft, continued: a full request is recorded, never blocked", soft, true, full, away, stopDecision{Record: true, Full: true}},
		{"soft, continued: complete work never blocks", soft, true, done, away, stopDecision{Clear: true}},
		{"off: a chat passes, nothing recorded or cleared", off, false, chat, away, stopDecision{}},
		{"off: a full request passes", off, false, full, away, stopDecision{}},
		{"off: complete work is sent back by the finish check", off, false, done, away, stopDecision{Reason: askGuardReasonFinish}},
		{"off, continued: never blocks", off, true, done, away, stopDecision{}},
		{"off, finish off: complete work passes", offNoFinish, false, done, away, stopDecision{}},
	} {
		assert.Equal(t, tc.want, decideStopMode(tc.m, tc.active, false, tc.v, tc.r), tc.name)
	}
	assert.Equal(t, stopDecision{}, decideStopMode(off, false, true, nil, away), "off: an empty message clears nothing")
	assert.Equal(t, stopDecision{Clear: true}, decideStopMode(soft, false, true, nil, away), "soft: an empty message clears")
	assert.Equal(t, decideStop(false, false, chat, away), decideStopMode(strictModes, false, false, chat, away),
		"strict and on is the Part 4.5 table")
}

// TestProj13_SoftNeverSendsBackAndAlwaysRecords: under soft, with the owner
// away, a short question and a full request both pass and are recorded — the
// full one with the message's own text, marked Full (spec §7.1).
func TestProj13_SoftNeverSendsBackAndAlwaysRecords(t *testing.T) {
	const fullMessage = "Please review docs/specs/a.md and run the staging check before I go on."
	for _, tc := range []struct {
		name, message, verdict string
		want                   db.ChatQuestion
	}{
		{"chat", e1Message, e1Verdict, db.ChatQuestion{Question: "Use snake_case or camelCase for the new keys?",
			Options: []db.ChatQuestionOption{{Label: "snake_case"}, {Label: "camelCase"}}}},
		{"full", fullMessage, verdictJSON("full"),
			db.ChatQuestion{Question: fullMessage, Options: []db.ChatQuestionOption{}, Level: asks.LevelFull}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, pid, row := stopGuardFixture(t)
			require.NoError(t, database.SetWorkbenchMethodology(pid, db.WorkbenchMethodology{AskGuard: workbenchmethod.AskGuardSoft}))
			useAskGuardGen(t, &stubAskGuardGen{reply: tc.verdict})

			out, _, err := runAskGuardStopHook(t, strconv.FormatInt(pid, 10), strings.NewReader(guardPayload(tc.message, false)))

			require.NoError(t, err)
			assert.Empty(t, out, "soft never sends a request back")
			assert.Equal(t, &tc.want, storedChatQuestion(t, database, row))
		})
	}
}

// TestProj13_SoftPassesWhenTheRecordFails: under soft a record that fails
// (a prompt stamped after this Stop makes it stale) passes too — strict
// sends it back (row 9), soft never does — and nothing is recorded.
func TestProj13_SoftPassesWhenTheRecordFails(t *testing.T) {
	for _, tc := range []struct{ name, message, verdict string }{
		{"chat", e1Message, e1Verdict},
		{"full", "Please review docs/specs/a.md before I go on.", verdictJSON("full")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, pid, row := stopGuardFixture(t)
			require.NoError(t, database.SetWorkbenchMethodology(pid, db.WorkbenchMethodology{AskGuard: workbenchmethod.AskGuardSoft}))
			_, err := database.Exec(`UPDATE terminal_sessions SET agent_state = 'working', agent_state_at = ? WHERE id = ?`,
				db.AgentStateStamp(time.Now().Add(time.Minute)), row)
			require.NoError(t, err)
			useAskGuardGen(t, &stubAskGuardGen{reply: tc.verdict})

			out, _, err := runAskGuardStopHook(t, strconv.FormatInt(pid, 10), strings.NewReader(guardPayload(tc.message, false)))

			require.NoError(t, err)
			assert.Empty(t, out, "soft never sends a failed record back")
			assert.Nil(t, storedChatQuestion(t, database, row), "nothing recorded")
		})
	}
}

func TestAskGuardFullTextKeepsAShortMessageWhole(t *testing.T) {
	assert.Equal(t, "short", askGuardFullText("  short \n"))
	exact := strings.Repeat("a", askGuardFullQuestionRunes)
	assert.Equal(t, exact, askGuardFullText(exact))
}

// TestAskGuardFullTextKeepsTheStartAndTheEnd: a message past the cap keeps
// its opening paragraph (the context) and its closing questions, cut at
// paragraph boundaries around the cut mark, within the cap (#1202: the old
// tail-only clip lost the start mid-sentence).
func TestAskGuardFullTextKeepsTheStartAndTheEnd(t *testing.T) {
	para := func(tag string) string { return tag + " " + strings.Repeat("слово ", 60) + "конец." }
	var paras []string
	for i := range 60 {
		paras = append(paras, para(fmt.Sprintf("P%02d", i)))
	}
	paras[0] = "Ты прав, это не регрессия."
	paras[len(paras)-1] = "Два вопроса: 1. A или B? 2. Ждать или отправлять?"
	message := strings.Join(paras, "\n\n")
	require.Greater(t, utf8.RuneCountInString(message), askGuardFullQuestionRunes)

	got := askGuardFullText(message)

	assert.LessOrEqual(t, utf8.RuneCountInString(got), askGuardFullQuestionRunes)
	assert.True(t, strings.HasPrefix(got, "Ты прав, это не регрессия.\n\n"), "the start survives")
	assert.True(t, strings.HasSuffix(got, "Два вопроса: 1. A или B? 2. Ждать или отправлять?"), "the end survives")
	head, tail, ok := strings.Cut(got, askGuardCutMark)
	require.True(t, ok, "one cut mark between the kept parts")
	assert.NotContains(t, tail, askGuardCutMark)
	for _, part := range append(strings.Split(head, "\n\n"), strings.Split(tail, "\n\n")...) {
		assert.Contains(t, paras, part, "every kept paragraph is whole")
	}
}

// TestAskGuardFullTextWithoutBreaksStaysWithinTheCap: one endless line has
// no paragraph or word to cut at; the cut falls between runes, start and end
// kept.
func TestAskGuardFullTextWithoutBreaksStaysWithinTheCap(t *testing.T) {
	message := "S" + strings.Repeat("я", 2*askGuardFullQuestionRunes) + "E"

	got := askGuardFullText(message)

	assert.Equal(t, askGuardFullQuestionRunes, utf8.RuneCountInString(got))
	assert.True(t, strings.HasPrefix(got, "Sя"))
	assert.True(t, strings.HasSuffix(got, "яE"))
	assert.Contains(t, got, askGuardCutMark)
}

// TestProj13_OffWithFinishOffCallsNoModel: with both checks off — set in
// the app or in the folder file — the Stop guard ends the turn before any
// model call and records or clears nothing (spec §7.1).
func TestProj13_OffWithFinishOffCallsNoModel(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(t *testing.T, database *db.DB, pid int64)
	}{
		{"personal", func(t *testing.T, database *db.DB, pid int64) {
			require.NoError(t, database.SetWorkbenchMethodology(pid, db.WorkbenchMethodology{
				AskGuard: workbenchmethod.AskGuardOff, FinishCheck: workbenchmethod.FinishOff}))
		}},
		// Board #558: only the owner's setting weakens the checks (the folder
		// file no longer can); a file saying strict and on does not undo it.
		{"personal over a strict folder file", func(t *testing.T, database *db.DB, pid int64) {
			writeWorkbenchWorkflow(t, database, pid, "---\nask_guard: strict\nfinish_check: on\n---\n")
			require.NoError(t, database.SetWorkbenchMethodology(pid, db.WorkbenchMethodology{
				AskGuard: workbenchmethod.AskGuardOff, FinishCheck: workbenchmethod.FinishOff}))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, pid, row := stopGuardFixture(t)
			tc.set(t, database, pid)
			seedOlderQuestion(t, database, pid, row)
			gen := &stubAskGuardGen{reply: verdictJSON("full")}
			useAskGuardGen(t, gen)

			out, _, err := runAskGuardStopHook(t, strconv.FormatInt(pid, 10), strings.NewReader(guardPayload("Review the spec, please.", false)))

			require.NoError(t, err)
			assert.Empty(t, out)
			assert.Zero(t, gen.calls, "no model call")
			q := storedChatQuestion(t, database, row)
			require.NotNil(t, q, "nothing cleared")
			assert.Equal(t, "An older question?", q.Question)
		})
	}
}

// TestProj13_FolderFileNeverWeakensTheGuard (board #558, owner decision ask
// #303 q4): the folder's .watchtower/workflow.md is repo content (any clone,
// a pulled branch, or the agent editing its own worktree), so its
// ask_guard: off and finish_check: off leave the guard strict and on: a full
// request is sent back and the question tool is still denied. Only the
// owner's personal setting weakens a check.
func TestProj13_FolderFileNeverWeakensTheGuard(t *testing.T) {
	database, pid, _ := stopGuardFixture(t)
	writeWorkbenchWorkflow(t, database, pid, "---\nask_guard: off\nfinish_check: off\n---\nTeam rules.\n")
	gen := &stubAskGuardGen{reply: verdictJSON("full")}
	useAskGuardGen(t, gen)
	raw := strconv.FormatInt(pid, 10)

	out, _, err := runAskGuardStopHook(t, raw, strings.NewReader(guardPayload("Review the spec, please.", false)))

	require.NoError(t, err)
	assert.Equal(t, guardBlock(t, askGuardReasonFull), out, "strict: a full request is sent back")
	assert.Equal(t, 1, gen.calls)

	out, _, err = runAskGuard(t, raw, strings.NewReader(askToolPayload("AskUserQuestion")))
	require.NoError(t, err)
	assert.Equal(t, denialWith(t, askToolDenialReasonAway), out, "strict: the question tool is denied")
}

// TestProj13_UnreadableModeIsStrict: when the modes cannot be read the
// guard runs strict with the finish check on (spec §7: a database failure
// resolves to strict + on; the folder file's off has not counted since
// board #558 either).
func TestProj13_UnreadableModeIsStrict(t *testing.T) {
	database, pid, _ := stopGuardFixture(t)
	writeWorkbenchWorkflow(t, database, pid, "---\nask_guard: off\nfinish_check: off\n---\n")
	_, err := database.Exec(`ALTER TABLE projects DROP COLUMN ask_guard_mode`)
	require.NoError(t, err)
	useAskGuardGen(t, &stubAskGuardGen{reply: verdictJSON("full")})

	out, _, err := runAskGuardStopHook(t, strconv.FormatInt(pid, 10), strings.NewReader(guardPayload("Review the spec, please.", false)))

	require.NoError(t, err)
	assert.Equal(t, guardBlock(t, askGuardReasonFull), out, "strict: a full request is sent back")
	assert.Equal(t, strictModes, askGuardModesFor(filepath.Join(t.TempDir(), "missing.db"), askGuardTarget{workbenchID: pid}),
		"no database at all reads as strict")
}

// The Codex Stop guard follows the modes through its row.
func TestProj13_CodexStopFollowsTheMode(t *testing.T) {
	database, pid, row := codexRowFixture(t, codexTUISession)
	require.NoError(t, database.SetWorkbenchMethodology(pid, db.WorkbenchMethodology{AskGuard: workbenchmethod.AskGuardSoft}))
	useAskGuardGen(t, &stubAskGuardGen{reply: e1Verdict})

	out, _ := runCodexAskStop(t, codexPayload(t, "stop", map[string]any{"last_assistant_message": e1Message}))

	assert.Empty(t, out, "soft: an away question is not sent back")
	q := storedChatQuestion(t, database, row)
	require.NotNil(t, q)
	assert.Equal(t, "Use snake_case or camelCase for the new keys?", q.Question)
}

// writeWorkbenchWorkflow writes the workflow.md of workbench pid's folder.
func writeWorkbenchWorkflow(t *testing.T, database *db.DB, pid int64, content string) {
	t.Helper()
	var folder string
	require.NoError(t, database.QueryRow(`SELECT folder_path FROM projects WHERE id = ?`, pid).Scan(&folder))
	require.NoError(t, os.MkdirAll(filepath.Join(folder, ".watchtower"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(folder, workbenchmethod.FileRel), []byte(content), 0o644))
}

// TestProj13_PreToolUseFollowsMode is spec §7.2: strict always denies (the
// reason by presence), soft denies only while the owner is away, off never
// denies; an unreadable mode is strict. Claude Code's AskUserQuestion and
// Codex's request_user_input alike.
func TestProj13_PreToolUseFollowsMode(t *testing.T) {
	for _, tc := range []struct {
		mode string
		here bool
		want string
	}{
		{workbenchmethod.AskGuardStrict, true, askToolDenialReasonPresent},
		{workbenchmethod.AskGuardStrict, false, askToolDenialReasonAway},
		{workbenchmethod.AskGuardSoft, true, ""},
		{workbenchmethod.AskGuardSoft, false, askToolDenialReasonAway},
		{workbenchmethod.AskGuardOff, true, ""},
		{workbenchmethod.AskGuardOff, false, ""},
		{"", false, askToolDenialReasonAway}, // an unknown mode reads as strict
	} {
		assert.Equal(t, tc.want, askToolReasonFor(tc.mode, tc.here), "%q here=%v", tc.mode, tc.here)
	}

	t.Run("claude", func(t *testing.T) {
		database, pid, row := stopGuardFixture(t)
		raw := strconv.FormatInt(pid, 10)
		ask := func() string {
			t.Helper()
			out, _, err := runAskGuard(t, raw, strings.NewReader(askToolPayload("AskUserQuestion")))
			require.NoError(t, err)
			return out
		}
		require.NoError(t, database.SetWorkbenchMethodology(pid, db.WorkbenchMethodology{AskGuard: workbenchmethod.AskGuardSoft}))
		assert.Equal(t, denialWith(t, askToolDenialReasonAway), ask(), "soft, away: denied")
		setOwnerPresence(t, database, row, time.Now())
		assert.Empty(t, ask(), "soft, present: allowed")
		require.NoError(t, database.SetWorkbenchMethodology(pid, db.WorkbenchMethodology{AskGuard: workbenchmethod.AskGuardOff}))
		setOwnerPresence(t, database, nil, time.Now())
		assert.Empty(t, ask(), "off: allowed")
		_, err := database.Exec(`ALTER TABLE projects DROP COLUMN ask_guard_mode`)
		require.NoError(t, err)
		assert.Equal(t, denialWith(t, askToolDenialReasonAway), ask(), "an unreadable mode is strict")
	})
	t.Run("codex", func(t *testing.T) {
		database, pid, row := codexRowFixture(t, codexTUISession)
		ask := string(codexHookFixture(t, "pre_tool_use_request_user_input"))
		require.NoError(t, database.SetWorkbenchMethodology(pid, db.WorkbenchMethodology{AskGuard: workbenchmethod.AskGuardSoft}))
		out, _ := runCodexAskTool(t, ask)
		assert.Equal(t, denialWith(t, askToolDenialReasonAway), out, "soft, away: denied")
		setOwnerPresence(t, database, row, time.Now())
		out, _ = runCodexAskTool(t, ask)
		assert.Empty(t, out, "soft, present: allowed")
		require.NoError(t, database.SetWorkbenchMethodology(pid, db.WorkbenchMethodology{AskGuard: workbenchmethod.AskGuardOff}))
		setOwnerPresence(t, database, nil, time.Now())
		out, _ = runCodexAskTool(t, ask)
		assert.Empty(t, out, "off: allowed")
	})
}

// TestProj13_UnreadableSessionVariableIsStrict: a terminal-session variable
// that is present but unreadable never resolves the workbench's modes (which
// here say off — the owner's setting since board #558, when the folder file
// stopped weakening a check): both hooks run strict. An absent variable keeps
// the owner's off.
func TestProj13_UnreadableSessionVariableIsStrict(t *testing.T) {
	t.Run("pre-tool-use", func(t *testing.T) {
		database, pid, _ := stopGuardFixture(t)
		require.NoError(t, database.SetWorkbenchMethodology(pid, db.WorkbenchMethodology{AskGuard: workbenchmethod.AskGuardOff}))
		ask := func() string {
			t.Helper()
			out, _, err := runAskGuard(t, strconv.FormatInt(pid, 10), strings.NewReader(askToolPayload("AskUserQuestion")))
			require.NoError(t, err)
			return out
		}
		t.Setenv(terminalSessionEnv, "not-a-number")
		assert.Equal(t, denialWith(t, askToolDenialReasonAway), ask(), "unreadable variable: strict")
		require.NoError(t, os.Unsetenv(terminalSessionEnv))
		assert.Empty(t, ask(), "absent variable: the owner's off applies")
	})
	t.Run("stop", func(t *testing.T) {
		database, pid, _ := stopGuardFixture(t)
		require.NoError(t, database.SetWorkbenchMethodology(pid, db.WorkbenchMethodology{
			AskGuard: workbenchmethod.AskGuardOff, FinishCheck: workbenchmethod.FinishOff}))
		gen := &stubAskGuardGen{reply: verdictJSON("full")}
		useAskGuardGen(t, gen)
		t.Setenv(terminalSessionEnv, "not-a-number")

		_, _, err := runAskGuardStopHook(t, strconv.FormatInt(pid, 10), strings.NewReader(guardPayload("Review the spec, please.", false)))

		require.NoError(t, err)
		assert.NotZero(t, gen.calls, "strict + on: the request is classified (off + off would call no model)")
	})
}
