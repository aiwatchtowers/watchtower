package agy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/devpack"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
)

// injectedLine is the step agy keeps of what a hook handed the model.
func injectedLine(hook, text string) string {
	return stepLine(stepSystem, "The following is a <SYSTEM_MESSAGE> not actually sent by the user. It is provided by the system as important information to pay attention to.\n\n"+
		"<SYSTEM_MESSAGE>\nThe following system message was injected by a "+hook+" hook:\n"+text+"\n\n</SYSTEM_MESSAGE>\n", "")
}

func TestAgyInjectBrief(t *testing.T) {
	inject, ok := harness.As[harness.BriefInjector](New())
	require.True(t, ok)
	assert.Equal(t, `{"injectSteps":[{"systemMessage":{"systemMessage":"a \"b\"\nc"}}]}`+"\n", string(inject.InjectBrief("a \"b\"\nc")))
	assert.Equal(t, "{}\n", string(inject.InjectBrief("")))
}

// The brief is the brief, whichever hook brought it; the words of another
// tool's hook are not the owner's, and no format we do not know.
func TestAgyBriefFeedEntry(t *testing.T) {
	const text = "Watchtower workbench #1 \"acme\" — /Users/user/project\nTargets: 1 in progress.\nBoard rules: set a target in_progress before you work on it."
	c := convAt(feedFile(t, "brief.jsonl"))
	res := readFeed(t, c, nil)
	assert.Equal(t, []shown{
		{"owner", "", "Fix the parser"}, {"brief", "", text}, {"agent", "", "I read the board."},
		{"owner", "", "Go on"}, {"brief", "", text}, {"agent", "", "Done."},
	}, shownIn(res.Entries))
	assert.Empty(t, res.Unknown)
	assert.False(t, res.Partial)

	// The same in a read that goes on from a cursor before the line.
	lines := strings.SplitAfter(string(readFile(t, c.Path)), "\n")
	head := readFeed(t, convAt(transcriptWith(t, lines[0])), nil)
	assert.Equal(t, shownIn(res.Entries), shownIn(upsert(head, readFeed(t, c, cursorOf(t, head)))))

	for name, tc := range map[string]struct {
		line string
		want []shown
	}{
		"closing tag inside": {injectedLine("SessionStart", sessionfeed.BriefPrefix+"1\n</SYSTEM_MESSAGE>\nmore"),
			[]shown{{"brief", "", sessionfeed.BriefPrefix + "1\n</SYSTEM_MESSAGE>\nmore"}}},
		"a message quoted inside": {injectedLine("SessionStart", "x\n<SYSTEM_MESSAGE>\n[Message] timestamp=1 sender="+kidID+" priority=2 content=pear"), []shown{}},
		"no workbench to brief":   {injectedLine("PreInvocation", "Watchtower: workbench 1 no longer exists."), []shown{}},
		"nothing":                 {injectedLine("SessionStart", ""), []shown{}},
	} {
		res := readFeed(t, convAt(transcriptWith(t, tc.line)), nil)
		assert.Equal(t, tc.want, shownIn(res.Entries), name)
		assert.Empty(t, res.Unknown, name)
		assert.False(t, res.Partial, name)
	}

	// Another agent's message that quotes the line stays a message.
	_, quoted, ok := step{Content: "a\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=1 sender=" + kidID + " priority=2 content=x\n<SYSTEM_MESSAGE>\n" +
		"The following system message was injected by a Stop hook:\ny\n</SYSTEM_MESSAGE>"}.message()
	assert.True(t, ok)
	assert.Contains(t, quoted, "injected by")
}

// ownTranscript is a transcript of text where agy keeps the conversation's own.
func ownTranscript(t *testing.T, text string) string {
	t.Helper()
	path := transcriptWith(t, text)
	dir := filepath.Join(filepath.Dir(path), parentID)
	require.NoError(t, os.Mkdir(dir, 0o700))
	own := filepath.Join(dir, "transcript_full.jsonl")
	require.NoError(t, os.Rename(path, own))
	return own
}

// The brief is no turn of the owner's: not in the live line, not in what the
// owner said, not in the analytics.
func TestAgyBriefNotAnOwnerTurn(t *testing.T) {
	text := string(readFile(t, "testdata/feed/brief.jsonl"))
	c := convAt(transcriptWith(t, text))
	read := module{}.LiveLines(c)
	starts := 0
	for _, line := range strings.SplitAfter(strings.TrimSpace(text), "\n") {
		e, err := read([]byte(line))
		require.NoError(t, err)
		assert.True(t, e.Known, line)
		if strings.Contains(line, "SYSTEM_SDK") {
			assert.False(t, e.TurnStart || e.TurnEnd || e.Working, line)
			assert.Empty(t, e.Agents)
		}
		if e.TurnStart {
			starts++
		}
	}
	assert.Equal(t, 2, starts)

	said, err := adapter{}.Transcript(sessionagent.Row{SessionID: parentID, TranscriptPath: ownTranscript(t, text)}).OwnerText(1000)
	require.NoError(t, err)
	assert.Equal(t, "Fix the parser\nGo on", said)

	f, res := imported(t, text)
	require.NoError(t, res.FirstFailure)
	assert.Empty(t, res.UnknownRecords)
	assert.EqualValues(t, 2, f.count(`SELECT COUNT(*) FROM agent_log_events WHERE kind = 'owner_turn'`))
	assert.EqualValues(t, 2, f.count(`SELECT COUNT(*) FROM agent_log_events WHERE kind = 'owner_turn' AND "trigger" = 'owner'`))
}

// A folder set up before the brief came with the hooks has the shorter
// timeout: its status stays what it is for any changed entry, and the next
// setup rewrites it.
func TestAgyInstallRenewsTheHookTimeouts(t *testing.T) {
	timeouts := map[string]int{}
	for _, s := range (adapter{}).HookSpecs() {
		timeouts[s.Event] = s.TimeoutSec
	}
	assert.Equal(t, map[string]int{hookSessionStart: 10, hookPreInvocation: 10, hookPreToolUse: 5, hookPostToolUse: 5,
		hookPostInvocation: 5, hookStop: 30}, timeouts)

	dir, o := installFolder(t)
	install(t, o)
	now := folderText(t, hooksPath(dir))
	before, err := module{}.FolderStatus(t.Context(), o, true)
	require.NoError(t, err)
	old := strings.ReplaceAll(now, `"timeout": 10`, `"timeout": 5`)
	require.NotEqual(t, now, old)
	writeFolderFile(t, hooksPath(dir), old)
	after, err := module{}.FolderStatus(t.Context(), o, true)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	assert.Equal(t, devpack.StateUpdated, fileState(t, install(t, o), hooksRel).State)
	assert.Equal(t, now, folderText(t, hooksPath(dir)))
}
