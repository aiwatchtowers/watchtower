package sessionfeed

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const unreadAt = "2026-12-31T09:05:00Z"

var (
	tooLong = strings.Repeat("x", MaxLineBytes+1)
	picture = `{"type":"image","source":{"type":"base64","data":"` + tooLong + `"}}`
)

// claudeLine is a user record in Claude Code's own order: its id and time come
// after the message.
func claudeLine(content string) string {
	return `{"parentUuid":null,"isSidechain":false,"type":"user","message":{"role":"user","content":` + content + `},"uuid":"u1","timestamp":"` + unreadAt + `"}`
}

func codexLine(typ, payload string) string {
	return `{"timestamp":"` + unreadAt + `","type":"` + typ + `","payload":` + payload + `}`
}

// A record the parser passes over is told apart here: the owner's words are
// kept, the agent's and a tool's are not the owner's, and what cannot be told
// says so.
func TestReadMainFrom_RecordNotRead(t *testing.T) {
	note := []string{DoubtMark + unreadNote}
	words := []string{DoubtMark + "do not merge yet"}
	for _, tc := range []struct {
		name, line string
		codex      bool
		want       []string
	}{
		{"claude: words, then pictures", claudeLine(`[{"type":"text","text":"do not merge yet"},` + picture + `]`), false, words},
		{"claude: a picture first", claudeLine(`[` + picture + `,{"type":"text","text":"do not merge yet"}]`), false, note},
		{"claude: words cut by the limit", claudeLine(`[{"type":"text","text":"do not merge yet"},{"type":"text","text":"` + tooLong + `"}]`), false,
			[]string{DoubtMark + "do not merge yet " + unreadNote}},
		{"claude: a long text", claudeLine(`"do not merge yet` + tooLong + `"`), false, note},
		{"claude: a large tool result", claudeLine(`[{"tool_use_id":"t1","type":"tool_result","content":"` + tooLong + `"}]`), false, nil},
		{"claude: a refused call, words, then pictures", claudeLine(`[{"type":"tool_result","content":[{"type":"text","text":"` + refusedWithWords + `\nnot yet"},` + picture + `],"is_error":true,"tool_use_id":"t1"}]`), false,
			[]string{DoubtMark + "not yet"}},
		{"claude: a large result that quotes a refusal", claudeLine(`[{"type":"tool_result","is_error":false,"content":[{"type":"text","text":"` + refusedWithWords + `\nnot yet"},` + picture + `],"tool_use_id":"t1"}]`), false, nil},
		{"claude: an agent's record", `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + tooLong + `"}]}}`, false, nil},
		{"claude: a meta record", `{"isMeta":true,"type":"user","message":{"role":"user","content":"` + tooLong + `"}}`, false, nil},
		{"claude: words and pictures typed in a turn", `{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","prompt":[{"type":"text","text":"do not merge yet"},` + picture + `]}}`, false, words},
		{"claude: another attachment", `{"type":"attachment","attachment":{"type":"file","content":"` + tooLong + `"}}`, false, nil},
		{"claude: another kind of record", `{"type":"file-history-snapshot","snapshot":"` + tooLong + `"}`, false, nil},
		{"claude: a Watchtower line", claudeLine(`[{"type":"text","text":"Ask #12 answered (Q: A)"},` + picture + `]`), false, nil},
		{"claude: a broken owner's record", `{"type":"user","message":{"role":"user","content":"do not mer`, false, note},
		{"claude: a broken agent's record", `{"type":"assistant","message":{"role":"assistant","content":[{"type":"te`, false, nil},
		{"claude: an owner's record after a cut one", `{"type":"assistant","message":{"role":"assis` + claudeLine(`"do not merge yet"`), false, note},
		{"claude: content of another form", claudeLine(`{"parts":["do not merge yet"]}`), false, note},
		{"a long blank line", strings.Repeat(" ", 100), false, nil},
		{"no record at all", "\x00\x00\x00", false, note},
		{"codex: words, then pictures", codexLine("event_msg", `{"type":"item_completed","item":{"type":"UserMessage","id":"i1","content":[{"type":"text","text":"do not merge yet"},{"type":"image","image_url":"`+tooLong+`"}]}}`), true, words},
		{"codex: the older form, words first", codexLine("event_msg", `{"type":"user_message","message":"do not merge yet","images":["`+tooLong+`"]}`), true, words},
		{"codex: a long text", codexLine("event_msg", `{"type":"user_message","message":"do not merge yet`+tooLong+`"}`), true, note},
		{"codex: a large tool result", codexLine("response_item", `{"type":"function_call_output","output":"`+tooLong+`"}`), true, nil},
		{"codex: the agent's message", codexLine("event_msg", `{"type":"agent_message","message":"`+tooLong+`"}`), true, nil},
		{"codex: a broken record", `{"timestamp":"` + unreadAt + `","type":"event_msg","payload":{"type":"user_mess`, true, note},
		{"codex: a message of another form", codexLine("event_msg", `{"type":"user_message","message":{"text":"do not merge yet"}}`), true, note},
	} {
		for _, pack := range []bool{false, true} {
			if pack && !tc.codex {
				continue
			}
			t.Run(tc.name, func(t *testing.T) {
				var c Conversation
				before, after := userStr("u0", "one"), userStr("u9", "two")
				if tc.codex {
					before, after = codexUser("one"), codexUser("two")
					c = codexRolloutFile(t, []byte(before+tc.line+"\n"+after))
				} else {
					c = writeConv(t, t.TempDir(), "A", before+tc.line+"\n"+after)
				}
				if pack {
					compressInPlace(t, c.Path)
				}
				res, err := ReadMainFrom(context.Background(), c, nil)
				require.NoError(t, err)
				var got []string
				ids := map[string]bool{}
				for _, e := range res.Entries {
					if e.Text != "one" && e.Text != "two" {
						require.Equal(t, KindOwner, e.Kind)
						got = append(got, OwnerWords(e))
						ids[e.ID] = true
					}
				}
				assert.Equal(t, tc.want, got)
				assert.Len(t, ids, len(tc.want))

				// The feed on screen stays as it is.
				feed, err := Build([]Conversation{c}, nil, nil)
				require.NoError(t, err)
				assert.Equal(t, []string{"one", "two"}, entryTexts(feed.Entries))
				// The same record, read from a cursor, is the same entry.
				again, err := ReadMainFrom(context.Background(), c, &Cursor{Conv: "A", Offset: int64(len(before))})
				require.NoError(t, err)
				for _, e := range again.Entries {
					if e.Text != "two" {
						assert.True(t, ids[e.ID])
					}
				}
			})
		}
	}
}

func TestReadMainFrom_RecordNotReadKeepsItsTime(t *testing.T) {
	c := codexRolloutFile(t, []byte(codexLine("event_msg", `{"type":"user_message","message":"`+tooLong+`"}`)+"\n"))
	res, err := ReadMainFrom(context.Background(), c, nil)
	require.NoError(t, err)
	require.Len(t, res.Entries, 1)
	assert.Equal(t, time.Date(2026, 12, 31, 9, 5, 0, 0, time.UTC), res.Entries[0].At)
	// Claude Code writes the time after the message: it is not known then.
	c = writeConv(t, t.TempDir(), "A", claudeLine(`"`+tooLong+`"`)+"\n")
	res, err = ReadMainFrom(context.Background(), c, nil)
	require.NoError(t, err)
	require.Len(t, res.Entries, 1)
	assert.Zero(t, res.Entries[0].At)
}

func TestReadMainFrom_LastRecordStillWritten(t *testing.T) {
	c := writeConv(t, t.TempDir(), "A", userStr("u0", "one"))
	f, err := os.OpenFile(c.Path, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString(`{"type":"user","message":{"ro`)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	res, err := ReadMainFrom(context.Background(), c, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"one"}, entryTexts(res.Entries))
}

// Claude Code writes a queued line's type after the line itself, and another
// session's message names its origin there too.
func TestReadMainFrom_RecordNotReadWithItsTypeBehind(t *testing.T) {
	for name, tc := range map[string]struct {
		line string
		want []string
	}{
		"a queued line":         {`{"attachment":{"type":"queued_command","prompt":[{"type":"text","text":"do not merge yet"},` + picture + `]},"type":"attachment"}`, []string{DoubtMark + "do not merge yet"}},
		"a queued line's form":  {`{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","prompt":{"text":"do not merge yet"}}}`, []string{DoubtMark + unreadNote}},
		"the agent's message":   {`{"isSidechain":false,"message":{"role":"assistant","content":[{"type":"text","text":"` + tooLong + `"}]},"type":"assistant"}`, nil},
		"another session's":     {`{"type":"user","origin":{"kind":"peer"},"message":{"role":"user","content":"` + tooLong + `"}}`, nil},
		"deeper than is looked": {`{"a":` + strings.Repeat("[", 100) + strings.Repeat("]", 99), []string{DoubtMark + unreadNote}},
	} {
		t.Run(name, func(t *testing.T) {
			c := writeConv(t, t.TempDir(), "A", tc.line+"\n")
			res, err := ReadMainFrom(context.Background(), c, nil)
			require.NoError(t, err)
			var got []string
			for _, e := range res.Entries {
				got = append(got, OwnerWords(e))
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

// What the owner types when he refuses a tool call stands in that call's
// result, behind Claude Code's fixed words.
func TestReadMainFrom_RefusedToolCall(t *testing.T) {
	const (
		opening = "The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). "
		said    = opening + "To tell you how to proceed, the user said:\n"
		denied  = "Permission for this tool use was denied. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). "
	)
	result := func(content any, isError bool) map[string]any {
		b := map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": content}
		if isError {
			b["is_error"] = true
		}
		return b
	}
	for name, tc := range map[string]struct {
		blocks []map[string]any
		want   []string
	}{
		"words":                     {[]map[string]any{result(said+"no, do not merge yet\nask me first", true)}, []string{"no, do not merge yet\nask me first"}},
		"words in a list of blocks": {[]map[string]any{result([]map[string]any{{"type": "text", "text": said + "no"}}, true)}, []string{"no"}},
		"the other form":            {[]map[string]any{result(denied+"The user said:\nno", true)}, []string{"no"}},
		"two calls refused":         {[]map[string]any{result("ok", false), result(said+"no", true), result(opening+"STOP what you are doing and wait for the user to tell you how to proceed.", true)}, []string{"no"}},
		"no words":                  {[]map[string]any{result(opening+"STOP what you are doing and wait for the user to tell you how to proceed.", true)}, nil},
		"nothing behind the marker": {[]map[string]any{result(said, true)}, nil},
		"ordinary output":           {[]map[string]any{result(said+"no", false)}, nil},
		"inside a failed output":    {[]map[string]any{result("exit 1\n"+said+"no", true)}, nil},
		"denied from the phone":     {[]map[string]any{result(said+RefusedFromPhone, true)}, nil},
		"denied at the Mac":         {[]map[string]any{result(said+RefusedAtMac, true)}, nil},
		"denied by Watchman":        {[]map[string]any{result(denied+"The user said:\n"+RefusedByWatchman, true)}, nil},
		"sent back by Watchman":     {[]map[string]any{result(said+RefusedSentBackPrefix+"Run the step alone.", true)}, nil},
		"a line of Watchtower's":    {[]map[string]any{result(said+"Ask #12 answered (Q: A)", true)}, nil},
		"ours and the owner's":      {[]map[string]any{result(said+RefusedFromPhone, true), result(said+"no", true)}, []string{"no"}},
		"the owner quotes ours":     {[]map[string]any{result(said+"why "+RefusedFromPhone, true)}, []string{"why " + RefusedFromPhone}},
		"another failure":           {[]map[string]any{result("the user said: no", true)}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			c := writeConv(t, t.TempDir(), "A", userStr("u0", "one")+userBlocks("u1", tc.blocks...))
			res, err := ReadMainFrom(context.Background(), c, nil)
			require.NoError(t, err)
			var got []string
			for _, e := range res.Entries {
				if e.Text == "one" {
					continue
				}
				assert.Equal(t, DoubtMark+e.Text, OwnerWords(e))
				assert.Equal(t, res.Entries[0].At, e.At)
				got = append(got, e.Text)
			}
			assert.Equal(t, tc.want, got)
			feed, err := Build([]Conversation{c}, nil, nil)
			require.NoError(t, err)
			assert.Equal(t, []string{"one"}, entryTexts(feed.Entries))
		})
	}
}
