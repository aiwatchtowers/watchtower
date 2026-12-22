package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/browserwire/wiretest"
	"watchtower/internal/db"
)

// browserRegistry holds the workbench tools with a fake Desktop, and the
// two card tools; chats offers browser_request to chats too.
func browserRegistry(t *testing.T, chats bool) (*Registry, *db.DB, *wiretest.Desktop) {
	t.Helper()
	d := db.OpenTestDB(t)
	desk := wiretest.New(t, "inst-a")
	reg := New(d)
	for _, tool := range []*Tool{NewBrowserRequest(BrowserDeps{Dial: desk.Dial, Chats: chats}), NewBrowserGrantCard(), NewBrowserSigninCard()} {
		require.NoError(t, reg.Register(tool))
	}
	return reg, d, desk
}

// browserSession is a live terminal session of a new workbench, and this
// process is inside it.
func browserSession(t *testing.T, d *db.DB) (wb, session int64) {
	t.Helper()
	folder := t.TempDir()
	res, err := d.Exec(`INSERT INTO projects (name, folder_path) VALUES ('acme', ?)`, folder)
	require.NoError(t, err)
	wb, err = res.LastInsertId()
	require.NoError(t, err)
	res, err = d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id)
		VALUES (?, 'claude', 't', ?, 'uuid')`, wb, folder)
	require.NoError(t, err)
	session, err = res.LastInsertId()
	require.NoError(t, err)
	t.Setenv(agentbrowser.SessionEnv, strconv.FormatInt(session, 10))
	t.Setenv(agentbrowser.ChatEnv, "")
	t.Chdir(folder)
	return wb, session
}

func browserChat(t *testing.T, d *db.DB) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('c', 1, 1)`)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// browserAllow is the owner's pick of one option.
const browserAllow = `{"answers":[{"id":"access","labels":["Allow, no cookies"],"other":""}]}`

const browserArgs = `{"hosts":["example.com"],"reason":"read the acme docs"}`

// A workbench session is always offered the tool, a chat only when its
// registry says so; it takes no workbench_id and is no write.
func TestBrowserRequestTool_Surfaces(t *testing.T) {
	for _, chats := range []bool{false, true} {
		reg, _, _ := browserRegistry(t, chats)
		tool, ok := reg.Get(BrowserRequestTool)
		require.True(t, ok)
		assert.Equal(t, AccessRead, tool.Access)
		assert.False(t, tool.AcceptsWorkbenchArg)
		for _, s := range append(AllChatSurfaces(), WorkbenchSurface, AutomationSurface, SurfaceWatchman, SurfaceInboxTuning) {
			want := s == WorkbenchSurface || chats && s == "main"
			names := map[string]bool{}
			for _, l := range reg.List(s) {
				names[l.Name] = true
			}
			assert.Equal(t, want, names[BrowserRequestTool], "chats=%v %s", chats, s)
			assert.False(t, names[db.BrowserGrantCardTool], s)
			assert.False(t, names[db.BrowserSigninCardTool], s)
		}
	}
}

// The session's request files the ask as the session's own, under the key
// its folder and environment prove.
func TestBrowserRequestTool_SessionFilesTheAsk(t *testing.T) {
	d := db.OpenTestDB(t)
	desk := wiretest.New(t, "inst-a")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reg := New(d)
	require.NoError(t, reg.Register(NewBrowserRequest(BrowserDeps{Dial: desk.Dial,
		clock: func(ctx context.Context, _ time.Duration) error { cancel(); return ctx.Err() }}))) // the session stops while it waits
	wb, session := browserSession(t, d)
	_, err := reg.CallRead(ctx, BrowserRequestTool, json.RawMessage(browserArgs), Binding{Surface: WorkbenchSurface, WorkbenchID: wb})
	require.ErrorIs(t, err, context.Canceled)
	g, ok, err := d.LatestBrowserGrant(context.Background(), fmt.Sprintf("session:%d", session))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, []string{"example.com"}, g.Domains)
	assert.False(t, g.EndedAt.Valid, "the ask stays")
	var status, summary string
	require.NoError(t, d.QueryRow(`SELECT status, summary FROM owner_asks WHERE id = ? AND session_id = ?`, g.AskID, session).Scan(&status, &summary))
	assert.Equal(t, "open", status)
	assert.Contains(t, summary, "read the acme docs")
	h := desk.Hellos()[0]
	assert.Equal(t, os.Getpid(), h.PID)
	assert.NotEmpty(t, h.Cwd)
}

// F23: the switch is read at each call, so the same server files the ask
// once the owner turned it on.
func TestBrowserRequestTool_SwitchOnWorksWithoutRestart(t *testing.T) {
	d := db.OpenTestDB(t)
	desk := wiretest.New(t, "inst-a")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reg := New(d)
	require.NoError(t, reg.Register(NewBrowserRequest(BrowserDeps{Dial: desk.Dial,
		clock: func(ctx context.Context, _ time.Duration) error { cancel(); return ctx.Err() }})))
	wb, _ := browserSession(t, d)
	b := Binding{Surface: WorkbenchSurface, WorkbenchID: wb}
	asks := func() (n int) {
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM owner_asks`).Scan(&n))
		return n
	}
	require.NoError(t, d.SetAgentBrowser(ctx, wb, false))
	text, err := reg.CallRead(ctx, BrowserRequestTool, json.RawMessage(browserArgs), b)
	require.NoError(t, err)
	assert.Equal(t, "off", text)
	assert.Zero(t, asks())
	require.NoError(t, d.SetAgentBrowser(ctx, wb, true))
	_, err = reg.CallRead(ctx, BrowserRequestTool, json.RawMessage(browserArgs), b)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 1, asks())
}

// The grant in force is answered with the command of the binary the process
// was wired with, to a session and to a chat.
func TestBrowserRequestTool_NamesTheCommand(t *testing.T) {
	d := db.OpenTestDB(t)
	desk := wiretest.New(t, "inst-a")
	ctx := context.Background()
	reg := New(d)
	require.NoError(t, reg.Register(NewBrowserRequest(BrowserDeps{Dial: desk.Dial, Chats: true, Bin: "/tmp/acme bin/watchtower"})))
	wb, session := browserSession(t, d)
	conv := browserChat(t, d)
	for key, b := range map[string]Binding{
		fmt.Sprintf("session:%d", session): {Surface: WorkbenchSurface, WorkbenchID: wb},
		fmt.Sprintf("chat:%d", conv):       {Surface: "main", ConversationID: conv},
	} {
		res, err := d.Exec(`INSERT INTO owner_asks (project_id, session_id, kind, title, payload, status, answer, level, origin)
			VALUES (?, ?, 'question', 't', '{}', 'answered', '{}', 'full', 'agent')`, wb, session)
		require.NoError(t, err)
		ask, err := res.LastInsertId()
		require.NoError(t, err)
		var g int64
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			g, err = d.InsertBrowserGrantTx(tx, db.BrowserGrant{AskID: ask, InstanceKey: key, InstanceID: "inst-a",
				Domains: []string{"example.com"}, CreatedAt: db.BrowserStamp(time.Now())})
			return err
		}))
		won, err := d.SetBrowserGrantDecision(ctx, g, []string{"example.com"}, "none", time.Now())
		require.NoError(t, err)
		require.True(t, won)
		text, err := reg.CallRead(ctx, BrowserRequestTool, json.RawMessage(browserArgs), b)
		require.NoError(t, err, key)
		assert.Equal(t, "allowed: example.com\nrun it as: '/tmp/acme bin/watchtower' browser <verb>", text, key)
	}
}

// A chat's request is the conversation's own, whatever terminal session the
// app was started from, and its card shows at the running turn.
func TestBrowserRequestTool_ChatFilesTheCard(t *testing.T) {
	reg, d, _ := browserRegistry(t, true)
	_, _ = browserSession(t, d)
	conv := browserChat(t, d)
	text, err := reg.CallRead(context.Background(), BrowserRequestTool, json.RawMessage(browserArgs),
		Binding{Surface: "main", ConversationID: conv, TurnIDFunc: func() string { return "turn-7" }})
	require.NoError(t, err)
	assert.Equal(t, agentbrowser.CardExpired(0), text, "ChatWait is zero here")
	g, ok, err := d.LatestBrowserGrant(context.Background(), fmt.Sprintf("chat:%d", conv))
	require.NoError(t, err)
	require.True(t, ok)
	card, err := d.GetAgentAction(g.ActionID)
	require.NoError(t, err)
	assert.Equal(t, db.BrowserGrantCardTool, card.Tool)
	assert.Equal(t, conv, card.ConversationID)
	assert.Equal(t, "main", card.Surface)
	assert.Equal(t, "turn-7", card.TurnID)
	assert.JSONEq(t, fmt.Sprintf(`{"hosts":["example.com"],"reason":"read the acme docs","instance_key":"chat:%d"}`, conv), card.ArgsJSON)
}

// The call's id reaches the request: the card names the helper whose call it
// is, and that helper's step waits.
func TestBrowserRequestTool_HelperIsNamed(t *testing.T) {
	d := db.OpenTestDB(t)
	conv := browserChat(t, d)
	var message, helper int64
	require.NoError(t, d.QueryRow(`INSERT INTO chat_messages (conversation_id, role, text, status, turn_id, created_at)
		VALUES (?, 'assistant', '', 'partial', 'turn-7', 1) RETURNING id`, conv).Scan(&message))
	require.NoError(t, d.QueryRow(`INSERT INTO chat_turn_helpers (message_id, seq, tool_id, description, started_at)
		VALUES (?, 1, 'task-1', 'Read the acme notes', 1) RETURNING id`, message).Scan(&helper))
	_, err := d.Exec(`INSERT INTO chat_turn_helper_events (helper_id, seq, event_key, kind, name, started_at)
		VALUES (?, 1, 'toolu_1', 'tool', 'browser_request', 1)`, helper)
	require.NoError(t, err)
	reg := New(d)
	require.NoError(t, reg.Register(NewBrowserGrantCard()))
	require.NoError(t, reg.Register(NewBrowserRequest(BrowserDeps{Dial: wiretest.New(t, "inst-a").Dial, Chats: true,
		WithAsker: func(reason, description string) string { return reason + "\nAsked by: " + description }})))
	_, err = reg.CallRead(context.Background(), BrowserRequestTool, json.RawMessage(browserArgs),
		Binding{Surface: "main", ConversationID: conv, ToolUseID: "toolu_1"})
	require.NoError(t, err)
	var reason string
	require.NoError(t, d.QueryRow(`SELECT reason FROM agent_actions`).Scan(&reason))
	assert.Equal(t, "read the acme docs\nAsked by: Read the acme notes", reason)
	var waiting bool
	require.NoError(t, d.QueryRow(`SELECT waiting FROM chat_turn_helper_events`).Scan(&waiting))
	assert.True(t, waiting)
}

// Wrong arguments, a chat the registry does not offer the tool to, a chat
// without a conversation, a chat with a context type (ask #2763: by its
// binding or by its stored row) and a process in no session file nothing.
func TestBrowserRequestTool_Refusals(t *testing.T) {
	for name, tc := range map[string]struct {
		chats bool
		args  string
		b     Binding
		want  string
	}{
		"no hosts":            {true, `{"hosts":[],"reason":"r"}`, Binding{Surface: "main", ConversationID: 1}, "hosts is required"},
		"no reason":           {true, `{"hosts":["example.com"],"reason":" "}`, Binding{Surface: "main", ConversationID: 1}, "reason is required"},
		"codex chat":          {false, browserArgs, Binding{Surface: "main", ConversationID: 1}, "not available on the main surface"},
		"target chat":         {true, browserArgs, Binding{Surface: "target", ConversationID: 1, ContextType: "target", ContextID: "7"}, "not available on the target surface"},
		"idea chat":           {true, browserArgs, Binding{Surface: "main", ConversationID: 1, ContextType: "idea", ContextID: "7"}, agentbrowser.MsgBigChatOnly},
		"stored idea chat":    {true, browserArgs, Binding{Surface: "main", ConversationID: 2}, agentbrowser.MsgBigChatOnly},
		"a chat that is gone": {true, browserArgs, Binding{Surface: "main", ConversationID: 99}, agentbrowser.MsgNoIdentity},
		"automation":          {true, browserArgs, Binding{Surface: AutomationSurface}, "not available"},
		"no chat id":          {true, browserArgs, Binding{Surface: "main"}, agentbrowser.MsgNoIdentity},
		"outside Watchtower":  {false, browserArgs, Binding{Surface: WorkbenchSurface}, agentbrowser.MsgNoIdentity},
	} {
		t.Run(name, func(t *testing.T) {
			reg, d, desk := browserRegistry(t, tc.chats)
			require.EqualValues(t, 1, browserChat(t, d))
			_, err := d.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at) VALUES (2, 'i', 'idea', '7', 1, 1)`)
			require.NoError(t, err)
			t.Setenv(agentbrowser.SessionEnv, "")
			t.Setenv(agentbrowser.ChatEnv, "")
			_, err = reg.CallRead(context.Background(), BrowserRequestTool, json.RawMessage(tc.args), tc.b)
			require.ErrorContains(t, err, tc.want)
			assert.Zero(t, desk.Dials())
			var n int
			require.NoError(t, d.QueryRow(`SELECT (SELECT COUNT(*) FROM browser_grants) + (SELECT COUNT(*) FROM agent_actions)`).Scan(&n))
			assert.Zero(t, n)
		})
	}
}

// No model proposes a card itself, on any surface and with any trust: a
// forged card would carry hosts of no request.
func TestBrowserCards_NeverProposed(t *testing.T) {
	reg, d, _ := browserRegistry(t, true)
	conv := browserChat(t, d)
	for _, tool := range []string{db.BrowserGrantCardTool, db.BrowserSigninCardTool} {
		got, ok := reg.Get(tool)
		require.True(t, ok)
		assert.True(t, got.AlwaysAsk)
		require.Error(t, reg.SetTrust(tool, "main", TrustExecute))
		require.NoError(t, d.SetToolTrust(tool, "main", "execute"))
		args := json.RawMessage(fmt.Sprintf(`{"hosts":["example.com"],"reason":"r","instance_key":"chat:%d"}`, conv))
		_, err := reg.Propose(context.Background(), tool, args, Binding{Surface: "main", ConversationID: conv})
		var verr *ValidationError
		require.ErrorAs(t, err, &verr)
		assert.Contains(t, verr.Msg, "not available")
		_, err = reg.ProposeSessionCall(context.Background(), tool, args, Binding{Surface: "main", ConversationID: conv, SessionToken: "s"})
		require.Error(t, err)
	}
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&n))
	assert.Zero(t, n)
}

// The owner's approve names an option; without one, or with other hosts, the
// card stays as it was. The apply after it changes nothing more, and a
// rejected card refuses.
func TestBrowserGrantCard_ApproveCarriesTheAnswer(t *testing.T) {
	reg, d, _ := browserRegistry(t, true)
	conv := browserChat(t, d)
	ctx := context.Background()
	file := func() int64 {
		g, _, err := d.FileBrowserGrantCard(db.AgentAction{Surface: "main", ConversationID: conv,
			ArgsJSON: fmt.Sprintf(`{"hosts":["example.com"],"reason":"r","instance_key":"chat:%d"}`, conv)},
			db.BrowserGrant{InstanceKey: fmt.Sprintf("chat:%d", conv), InstanceID: "inst-a", Domains: []string{"example.com"},
				CreatedAt: db.BrowserStamp(time.Now())})
		require.NoError(t, err)
		return g.ActionID
	}
	id := file()
	for patch, want := range map[string]string{
		``:                              "pick one of the card's options",
		`{"hosts":["example.net"]}`:     "takes only an answer",
		`{"answer":{"answers":[]}}`:     "names no option",
		`{"answer":{"dismissed":true}}`: "reject the card",
	} {
		sent, err := reg.OwnerPatch(id, json.RawMessage(patch))
		require.NoError(t, err)
		ok, err := reg.Approve(ctx, id, sent)
		var verr *ValidationError
		require.ErrorAs(t, err, &verr, patch)
		assert.False(t, ok)
		assert.Contains(t, verr.Msg, want)
		status, _ := rowStatus(t, d, id)
		assert.Equal(t, "pending", status, patch)
	}
	patch, err := reg.OwnerPatch(id, json.RawMessage(`{"answer":`+browserAllow+`}`))
	require.NoError(t, err)
	ok, err := reg.Approve(ctx, id, patch)
	require.NoError(t, err)
	require.True(t, ok)
	row, err := reg.Apply(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "applied", row.Status)
	require.NoError(t, agentbrowser.CardAnswered(db.BrowserGrantCardTool, json.RawMessage(row.ArgsJSON)))

	require.NoError(t, d.EndBrowserGrantWithdrawingAction(id, time.Now()))
	second := file()
	ok, err = reg.Reject(second)
	require.NoError(t, err)
	assert.True(t, ok)
}

// BROWSER-04: a patch that does not say who answered is refused, whatever
// approves the card, and the card stays with the owner.
func TestBROWSER04_UnmarkedCardAnswerRefused(t *testing.T) {
	reg, d, _ := browserRegistry(t, true)
	conv := browserChat(t, d)
	args := fmt.Sprintf(`{"hosts":["example.com"],"reason":"r","instance_key":"chat:%d"}`, conv)
	answers := map[string]string{db.BrowserGrantCardTool: browserAllow,
		db.BrowserSigninCardTool: `{"answers":[{"id":"signin","labels":["Done"],"other":""}]}`}
	for tool, answer := range answers {
		t.Run(tool, func(t *testing.T) {
			id, err := d.InsertAgentAction(db.AgentAction{Tool: tool, Surface: "main", ConversationID: conv, ArgsJSON: args})
			require.NoError(t, err)
			patch := json.RawMessage(`{"answer":` + answer + `}`)
			ok, err := reg.ApproveSeen(context.Background(), id, patch, "")
			require.ErrorContains(t, err, "does not say who")
			assert.False(t, ok)
			status, _ := rowStatus(t, d, id)
			assert.Equal(t, "pending", status)

			patch, err = reg.OwnerPatch(id, patch)
			require.NoError(t, err)
			ok, err = reg.ApproveSeen(context.Background(), id, patch, "")
			require.NoError(t, err)
			assert.True(t, ok)
		})
	}
}

// BROWSER-04: encoding/json reads a key in any case, so a mark in another
// case is a mark already there, and an answer with two marks is refused.
func TestBROWSER04_OddlyCasedMarkIsNotOverwritten(t *testing.T) {
	reg, d, _ := browserRegistry(t, true)
	conv := browserChat(t, d)
	args := fmt.Sprintf(`{"hosts":["example.com"],"reason":"r","instance_key":"chat:%d"}`, conv)
	for name, mark := range map[string]string{
		"capital":     `"Answered_By":"watchman"`,
		"long s":      `"an\u017fwered_by":"watchman"`,
		"empty":       `"ANSWERED_BY":""`,
		"beside ours": `"answered_by":"watchman","Answered_By":"owner"`,
	} {
		t.Run(name, func(t *testing.T) {
			id, err := d.InsertAgentAction(db.AgentAction{Tool: db.BrowserGrantCardTool, Surface: "main", ConversationID: conv, ArgsJSON: args})
			require.NoError(t, err)
			patch := json.RawMessage(`{"answer":` + browserAllow + `,` + mark + `}`)
			sent, err := reg.OwnerPatch(id, patch)
			require.NoError(t, err)
			assert.Equal(t, string(patch), string(sent), "no second mark")
			if _, err := reg.ApproveSeen(context.Background(), id, sent, ""); err != nil {
				return // refused
			}
			row, err := d.GetAgentAction(id)
			require.NoError(t, err)
			assert.Contains(t, row.ArgsJSON, `"answered_by":"watchman"`, "never the owner's")
		})
	}
}

// DEV-06 rule 1: a server of workbench A in a session of workbench B (or of
// none) files nothing.
func TestBrowserRequestTool_OtherWorkbenchsSessionRefused(t *testing.T) {
	reg, d, desk := browserRegistry(t, false)
	_, _ = browserSession(t, d)
	res, err := d.Exec(`INSERT INTO projects (name, folder_path) VALUES ('other', ?)`, t.TempDir())
	require.NoError(t, err)
	other, err := res.LastInsertId()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // a call that files would wait for minutes
	defer cancel()
	for _, bound := range []int64{other, 0} {
		_, err := reg.CallRead(ctx, BrowserRequestTool, json.RawMessage(browserArgs),
			Binding{Surface: WorkbenchSurface, WorkbenchID: bound})
		var verr *ValidationError
		require.ErrorAs(t, err, &verr)
		assert.Contains(t, verr.Msg, "works only inside a session of this workbench")
	}
	assert.Zero(t, desk.Dials())
	var n int
	require.NoError(t, d.QueryRow(`SELECT (SELECT COUNT(*) FROM browser_grants) + (SELECT COUNT(*) FROM owner_asks)`).Scan(&n))
	assert.Zero(t, n)
}
