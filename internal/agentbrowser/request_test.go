package agentbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/browserwire"
	"watchtower/internal/db"
)

// asker is a cli fixture whose caller files requests under a fake clock.
type asker struct {
	*cli
	mu   sync.Mutex
	now  time.Time
	tick func(elapsed time.Duration) // at each look, before the clock moves
	rd   RequestDeps
	from time.Time
	conv int64
}

func newAsker(t *testing.T) *asker {
	t.Helper()
	a := &asker{cli: newCLI(t), now: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
	a.from = a.now
	a.deps.Now = func() time.Time { a.mu.Lock(); defer a.mu.Unlock(); return a.now }
	a.rd = RequestDeps{ChatWait: 15 * time.Minute,
		Clock: func(ctx context.Context, d time.Duration) error {
			if a.tick != nil {
				a.tick(a.deps.Now().Sub(a.from))
			}
			a.mu.Lock()
			a.now = a.now.Add(d)
			a.mu.Unlock()
			return ctx.Err()
		}}
	return a
}

// newChatAsker is newAsker for a chat on no workbench.
func newChatAsker(t *testing.T) *asker {
	a := newAsker(t)
	a.conv = newChat(t, a.d, nil, nil)
	a.rd.Chat = CardChat{Surface: "main", TurnID: "turn-1"}
	return a
}

func (a *asker) caller() string {
	if a.conv > 0 {
		return "chat:" + strconv.FormatInt(a.conv, 10)
	}
	return a.key()
}

func (a *asker) ask(ctx context.Context, hosts ...string) (string, error) {
	a.rd.Deps = a.deps
	return Request(ctx, a.rd, a.caller(), hosts, "read the acme docs")
}

func (a *asker) latest(t *testing.T) db.BrowserGrant {
	t.Helper()
	g, ok, err := a.d.LatestBrowserGrant(context.Background(), a.caller())
	require.NoError(t, err)
	require.True(t, ok)
	return g
}

func (a *asker) card(t *testing.T) *db.AgentAction {
	t.Helper()
	card, err := a.d.GetAgentAction(a.latest(t).ActionID)
	require.NoError(t, err)
	require.NotNil(t, card)
	return card
}

// approve stores answer on the latest card as the Mac app's approve does.
func (a *asker) approve(t *testing.T, patch string) {
	t.Helper()
	card := a.card(t)
	args, err := AnswerCard(card.Tool, json.RawMessage(card.ArgsJSON), json.RawMessage(patch))
	require.NoError(t, err)
	ok, err := a.d.ApproveAgentActionWithArgs(card.ID, card.ArgsJSON, string(args))
	require.NoError(t, err)
	require.True(t, ok)
}

func (a *asker) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	require.NoError(t, a.d.QueryRow("SELECT COUNT(*) FROM "+table).Scan(&n))
	return n
}

// F1: without the app nothing is filed.
func TestBrowserRequest_NoDesktop(t *testing.T) {
	a := newAsker(t)
	a.deps.Dial = nil // the workspace folder holds no socket
	text, err := a.ask(context.Background(), "example.com")
	require.NoError(t, err)
	assert.Equal(t, "The agent browser runs inside the Watchtower app. Open Watchtower and try again.", text)
	assert.Zero(t, a.count(t, "owner_asks"))
	assert.Zero(t, a.count(t, "browser_grants"))
}

func TestBrowserRequest_BadArgs(t *testing.T) {
	a := newAsker(t)
	a.rd.Deps = a.deps
	for name, in := range map[string]struct {
		hosts  []string
		reason string
	}{"no hosts": {nil, "x"}, "no reason": {[]string{"example.com"}, " \n"}, "not a host": {[]string{"*"}, "x"}} {
		t.Run(name, func(t *testing.T) {
			_, err := Request(context.Background(), a.rd, a.key(), in.hosts, in.reason)
			requireWireCode(t, err, browserwire.CodeBadArgs)
		})
	}
	assert.Zero(t, a.desk.Dials())
}

// F7: one browser instance never has two requests.
func TestBrowserRequest_PendingReturnsSameAsk(t *testing.T) {
	a := newAsker(t)
	// Both calls are past the switch before either reads the grants.
	var both sync.WaitGroup
	both.Add(2)
	a.desk.On(browserwire.CmdEnsure, func(json.RawMessage) (any, *browserwire.Error) {
		both.Done()
		both.Wait()
		return map[string]string{"instance_id": testInstance}, nil
	})
	a.rd.Deps = a.deps
	texts, errs := make([]string, 2), make([]error, 2)
	var wg sync.WaitGroup
	for i := range texts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			texts[i], errs[i] = Request(context.Background(), a.rd, a.key(), []string{"example.com"}, "read the acme docs")
		}()
	}
	wg.Wait()
	require.NoError(t, errors.Join(errs...))
	want := fmt.Sprintf("waits for the owner, ask #%d", a.lastAsk(t))
	assert.Equal(t, []string{want, want}, texts)
	assert.Equal(t, 1, a.count(t, "owner_asks"))
	assert.Equal(t, 1, a.count(t, "browser_grants"))
}

// The race of F7 at its narrowest: both calls saw no request and both file.
func TestBrowserRequest_SecondFilerGetsTheFirstOnesRow(t *testing.T) {
	for name, a := range map[string]*asker{"session": newAsker(t), "chat": newChatAsker(t)} {
		t.Run(name, func(t *testing.T) {
			a.rd.Deps = a.deps
			r := &request{call: &call{deps: a.deps, key: a.caller(), conversationID: a.conv}, deps: a.rd,
				hosts: []string{"example.com"}, reason: "x"}
			if a.conv == 0 {
				r.sessionID, r.workbenchID = a.session, a.wb
			}
			first, err := r.file(testInstance)
			require.NoError(t, err)
			second, err := r.file(testInstance)
			require.NoError(t, err)
			assert.NotZero(t, first.ID)
			assert.Equal(t, first.ID, second.ID)
			assert.Equal(t, first.AskID, second.AskID)
			assert.Equal(t, first.ActionID, second.ActionID)
			assert.Equal(t, 1, a.count(t, "owner_asks")+a.count(t, "agent_actions"))
		})
	}
}

// F22.
func TestBrowserRequest_WorkbenchWaitThenPending(t *testing.T) {
	a := newAsker(t)
	text, err := a.ask(context.Background(), "example.com")
	require.NoError(t, err)
	id := a.lastAsk(t)
	assert.Equal(t, fmt.Sprintf("waits for the owner, ask #%d", id), text)
	assert.Equal(t, 2*time.Minute, a.deps.Now().Sub(a.from))
	assert.Equal(t, "open", a.askStatus(t, id))
	assert.False(t, a.latest(t).EndedAt.Valid)

	a.answer(t, id, grantAnswer(optNone, ""))
	a.opens()
	_, err = a.run(t, VerbOpen, VerbArgs{URL: "https://example.com/"})
	require.NoError(t, err)
	assert.Equal(t, []string{"example.com"}, a.latest(t).GrantedDomains)
}

// The answers a waiting call returns with, for both callers.
func TestBrowserRequest_Answered(t *testing.T) {
	ctx := context.Background()
	t.Run("ask allowed, domains edited", func(t *testing.T) {
		a := newAsker(t)
		a.tick = func(time.Duration) {
			if id := a.lastAsk(t); a.askStatus(t, id) == "open" {
				a.answer(t, id, grantAnswer(optNone, "example.net"))
			}
		}
		text, err := a.ask(ctx, "example.com")
		require.NoError(t, err)
		assert.Equal(t, "allowed: example.net", text)
		assert.Equal(t, 1, a.installs())
	})
	t.Run("ask refused", func(t *testing.T) {
		a := newAsker(t)
		a.tick = func(time.Duration) { a.answer(t, a.lastAsk(t), `{"answers":[],"dismissed":true}`) }
		text, err := a.ask(ctx, "example.com")
		require.NoError(t, err)
		assert.Equal(t, "refused", text)
		assert.True(t, a.latest(t).EndedAt.Valid)
	})
	t.Run("card allowed", func(t *testing.T) {
		a := newChatAsker(t)
		a.tick = func(time.Duration) { a.approve(t, `{"answer":`+grantAnswer(optNone, "")+`}`) }
		text, err := a.ask(ctx, "example.com")
		require.NoError(t, err)
		assert.Equal(t, "allowed: example.com", text)
		assert.Equal(t, 1, a.installs())
	})
	t.Run("card refused", func(t *testing.T) {
		a := newChatAsker(t)
		a.tick = func(time.Duration) {
			ok, err := a.d.RejectAgentAction(a.card(t).ID, []string{"pending"})
			require.NoError(t, err)
			require.True(t, ok)
		}
		text, err := a.ask(ctx, "example.com")
		require.NoError(t, err)
		assert.Equal(t, "refused", text)
		assert.True(t, a.latest(t).EndedAt.Valid)
	})
	t.Run("a verb read the answer first", func(t *testing.T) {
		a := newAsker(t)
		a.tick = func(time.Duration) {
			_, err := a.d.SetBrowserGrantDecision(ctx, a.latest(t).ID, []string{"example.com"}, "none", a.deps.Now())
			require.NoError(t, err)
		}
		text, err := a.ask(ctx, "example.com")
		require.NoError(t, err)
		assert.Equal(t, "allowed: example.com", text)
		assert.Zero(t, a.installs(), "the reader installs it")
	})
}

// What a filed card holds: the panel shows it from these.
func TestBrowserRequest_ChatCard(t *testing.T) {
	a := newChatAsker(t)
	a.tick = func(elapsed time.Duration) {
		if elapsed > 0 {
			return
		}
		card := a.card(t)
		assert.Equal(t, "browser_grant", card.Tool)
		assert.Equal(t, "main", card.Surface)
		assert.Equal(t, a.conv, card.ConversationID)
		assert.Equal(t, "turn-1", card.TurnID)
		assert.JSONEq(t, fmt.Sprintf(`{"hosts":["example.com","example.net"],"reason":"read the acme docs","instance_key":"chat:%d"}`, a.conv), card.ArgsJSON)
	}
	_, err := a.ask(context.Background(), "example.com", "example.net")
	require.NoError(t, err)
}

// F21: the card and its row go together.
func TestBrowserRequest_ChatCardExpires(t *testing.T) {
	a := newChatAsker(t)
	text, err := a.ask(context.Background(), "example.com")
	require.NoError(t, err)
	assert.Equal(t, "not answered within 15 minutes; ask again when needed", text)
	assert.Equal(t, 15*time.Minute, a.deps.Now().Sub(a.from))
	assert.Equal(t, "failed", a.card(t).Status)
	assert.Equal(t, text, a.card(t).Error)
	assert.True(t, a.latest(t).EndedAt.Valid)
	assert.Zero(t, a.installs())
}

// F21's race: the owner's answer lands between the last look and the expiry.
func TestBrowserRequest_AnswerBeatsTheExpiry(t *testing.T) {
	a := newChatAsker(t)
	now, looks := a.deps.Now, 0
	a.deps.Now = func() time.Time {
		at := now()
		if at.Sub(a.from) >= a.rd.ChatWait {
			if looks++; looks == 1 { // the deadline check itself
				a.approve(t, `{"answer":`+grantAnswer(optNone, "")+`}`)
			}
		}
		return at
	}
	text, err := a.ask(context.Background(), "example.com")
	require.NoError(t, err)
	assert.Equal(t, "allowed: example.com", text)
	assert.Equal(t, "approved", a.card(t).Status)
}

// F21: a stopped chat takes its card back; a stopped session leaves the ask
// for its next request.
func TestBrowserRequest_ChatStopWithdraws(t *testing.T) {
	a := newChatAsker(t)
	ctx, cancel := context.WithCancel(context.Background())
	a.tick = func(time.Duration) { cancel() }
	_, err := a.ask(ctx, "example.com")
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, "failed", a.card(t).Status)
	assert.Contains(t, a.card(t).Error, "withdrawn")
	assert.True(t, a.latest(t).EndedAt.Valid)
}

func TestBrowserRequest_SessionStopKeepsTheAsk(t *testing.T) {
	a := newAsker(t)
	ctx, cancel := context.WithCancel(context.Background())
	a.tick = func(time.Duration) { cancel() }
	_, err := a.ask(ctx, "example.com")
	require.ErrorIs(t, err, context.Canceled)
	id := a.lastAsk(t)
	assert.Equal(t, "open", a.askStatus(t, id))
	a.tick = nil
	text, err := a.ask(context.Background(), "example.com")
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("waits for the owner, ask #%d", id), text)
}

// A chat process killed while it waited leaves its card; the next request
// waits on that one.
func TestBrowserRequest_KilledChatsCardIsTakenOver(t *testing.T) {
	a := newChatAsker(t)
	a.rd.Deps = a.deps
	r := &request{call: &call{deps: a.deps, key: a.caller(), conversationID: a.conv}, deps: a.rd, hosts: []string{"example.com"}, reason: "x"}
	left, err := r.file(testInstance)
	require.NoError(t, err)
	a.tick = func(time.Duration) { a.approve(t, `{"answer":`+grantAnswer(optNone, "")+`}`) }
	text, err := a.ask(context.Background(), "example.com")
	require.NoError(t, err)
	assert.Equal(t, "allowed: example.com", text)
	assert.Equal(t, left.ID, a.latest(t).ID)
	assert.Equal(t, 1, a.count(t, "agent_actions"))
}

// The Desktop ends the grant (Stop, the switch turned off) under the wait.
func TestBrowserRequest_GrantEndedEndsTheWait(t *testing.T) {
	ctx := context.Background()
	for name, off := range map[string]bool{"stopped": false, "switched off": true} {
		t.Run(name, func(t *testing.T) {
			a := newAsker(t)
			a.tick = func(time.Duration) {
				if off {
					require.NoError(t, a.d.SetAgentBrowser(ctx, a.wb, false))
				}
				require.NoError(t, a.d.EndBrowserGrantWithdrawingAsk(a.wb, a.lastAsk(t), a.deps.Now()))
			}
			text, err := a.ask(ctx, "example.com")
			if off {
				require.NoError(t, err)
				assert.Equal(t, "off", text)
			} else {
				requireWireCode(t, err, browserwire.CodeNoGrant)
				assert.Contains(t, err.Error(), "withdrawn")
			}
			assert.Equal(t, time.Second, a.deps.Now().Sub(a.from), "at the next look")
		})
	}
}

// F10: Watchtower restarted before its sweep ended the row, and the owner
// answered the old question: it grants nothing.
func TestBrowserRequest_RestartUnderTheAnswer(t *testing.T) {
	a := newAsker(t)
	a.tick = func(time.Duration) {
		a.desk.Restart("inst-b")
		a.answer(t, a.lastAsk(t), grantAnswer(optNone, ""))
	}
	_, err := a.ask(context.Background(), "example.com")
	requireWireCode(t, err, browserwire.CodeNoGrant)
	assert.Contains(t, err.Error(), "the browser restarted; call browser_request again")
	assert.True(t, a.latest(t).EndedAt.Valid)
	assert.Empty(t, a.latest(t).GrantedAt)
	assert.Zero(t, a.installs())
}

// Watchtower closed before the answer was read: F1, and the answer stays for
// the next call.
func TestBrowserRequest_ClosedUnderTheAnswer(t *testing.T) {
	a := newAsker(t)
	a.tick = func(time.Duration) {
		a.answer(t, a.lastAsk(t), grantAnswer(optNone, ""))
		a.desk.RefuseHello(&browserwire.Error{Code: browserwire.CodeNoDesktop, Message: browserwire.MsgNoDesktop})
	}
	text, err := a.ask(context.Background(), "example.com")
	require.NoError(t, err)
	assert.Equal(t, browserwire.MsgNoDesktop, text)
	a.desk.RefuseHello(nil)
	text, err = a.ask(context.Background(), "example.com")
	require.NoError(t, err)
	assert.Equal(t, "allowed: example.com", text)
	assert.Equal(t, 1, a.count(t, "owner_asks"))
}

// The install fails half-way: the decision stands, and the caller hears it.
func TestBrowserRequest_InstallFails(t *testing.T) {
	a := newAsker(t)
	a.tick = func(time.Duration) { a.answer(t, a.lastAsk(t), grantAnswer(optNone, "")) }
	a.desk.On(browserwire.CmdInstallGrant, func(json.RawMessage) (any, *browserwire.Error) {
		return nil, &browserwire.Error{Code: browserwire.CodeClosed, Message: browserwire.MsgClosed}
	})
	_, err := a.ask(context.Background(), "example.com")
	requireWireCode(t, err, browserwire.CodeClosed)
	assert.NotEmpty(t, a.latest(t).GrantedAt)
}

// F23: the switch is read at each call.
func TestBrowserRequest_SwitchOnWorksWithoutRestart(t *testing.T) {
	a := newAsker(t)
	ctx := context.Background()
	require.NoError(t, a.d.SetAgentBrowser(ctx, a.wb, false))
	text, err := a.ask(ctx, "example.com")
	require.NoError(t, err)
	assert.Equal(t, "off", text)
	assert.Zero(t, a.desk.Dials())
	assert.Zero(t, a.count(t, "owner_asks"))
	require.NoError(t, a.d.SetAgentBrowser(ctx, a.wb, true))
	text, err = a.ask(ctx, "example.com")
	require.NoError(t, err)
	assert.Contains(t, text, "waits for the owner, ask #")
}

// An unreadable switch is not "off": the owner has nothing to turn on.
func TestBrowserRequest_UnreadableSwitch(t *testing.T) {
	a := newAsker(t)
	a.rd.Deps = a.deps
	_, err := Request(context.Background(), a.rd, "chat:9999", []string{"example.com"}, "x")
	requireWireCode(t, err, browserwire.CodeFailed)
}

func TestBrowserRequest_CoveredGrantReturnsAllowed(t *testing.T) {
	a := newAsker(t)
	a.granted(t, optNone, "example.com")
	waiting := a.file(t, "example.net") // does not hide the grant in force
	text, err := a.ask(context.Background(), "docs.example.com")
	require.NoError(t, err)
	assert.Equal(t, "allowed: example.com", text)
	assert.Equal(t, waiting, a.lastAsk(t), "no new ask")
	assert.Equal(t, a.from, a.deps.Now(), "at once")
}

// A request the owner answered while nobody waited is read by the next one;
// one that does not cover the hosts asks anew.
func TestBrowserRequest_AnsweredMeanwhile(t *testing.T) {
	for host, want := range map[string]string{"example.com": "allowed: example.com", "example.net": "waits for the owner"} {
		t.Run(host, func(t *testing.T) {
			a := newAsker(t)
			a.answer(t, a.file(t, "example.com"), grantAnswer(optNone, ""))
			text, err := a.ask(context.Background(), host)
			require.NoError(t, err)
			assert.Contains(t, text, want)
			assert.Equal(t, 1, a.installs())
		})
	}
}

// A dead answer is over before the new request: its row would be taken for
// one that waits.
func TestBrowserRequest_DeadAnswerIsEndedFirst(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		a := newAsker(t)
		old := a.file(t, "example.com")
		a.answer(t, old, `{"answers":[],"dismissed":true}`)
		text, err := a.ask(context.Background(), "example.com")
		require.NoError(t, err)
		assert.Equal(t, fmt.Sprintf("waits for the owner, ask #%d", a.lastAsk(t)), text)
		assert.Greater(t, a.lastAsk(t), old)
	})
	t.Run("not written", func(t *testing.T) {
		a := newAsker(t)
		old := a.file(t, "example.com")
		a.answer(t, old, `{"answers":[],"dismissed":true}`)
		_, err := a.d.Exec(`CREATE TRIGGER stuck BEFORE UPDATE OF ended_at ON browser_grants BEGIN SELECT RAISE(ABORT, 'stuck'); END`)
		require.NoError(t, err)
		_, err = a.ask(context.Background(), "example.com")
		requireWireCode(t, err, browserwire.CodeFailed)
		assert.Equal(t, old, a.lastAsk(t))
	})
}

// A grant row that cannot be written files no ask and no card (one
// transaction).
func TestBrowserRequest_FilingIsAllOrNothing(t *testing.T) {
	for name, a := range map[string]*asker{"session": newAsker(t), "chat": newChatAsker(t)} {
		t.Run(name, func(t *testing.T) {
			_, err := a.d.Exec(`CREATE TRIGGER stuck BEFORE INSERT ON browser_grants BEGIN SELECT RAISE(ABORT, 'stuck'); END`)
			require.NoError(t, err)
			_, err = a.ask(context.Background(), "example.com")
			require.Error(t, err)
			assert.Zero(t, a.count(t, "owner_asks")+a.count(t, "agent_actions"))
		})
	}
}

// BROWSER-04 for a chat's cards: an answer marked as Watchman's, or as
// nobody's, grants nothing and saves nothing.
func TestBROWSER04_ChatCardWatchmanAnswerRejected(t *testing.T) {
	ctx := context.Background()
	t.Run("grant", func(t *testing.T) {
		a := newChatAsker(t)
		a.tick = func(time.Duration) { a.approve(t, `{"answer":`+grantAnswer(optSaved, "")+`,"answered_by":"watchman"}`) }
		_, err := a.ask(ctx, "example.com")
		requireWireCode(t, err, browserwire.CodeNoGrant)
		assert.Contains(t, err.Error(), "not answered by the owner")
		assert.True(t, a.latest(t).EndedAt.Valid)
		assert.Empty(t, a.latest(t).GrantedAt)
		assert.Zero(t, a.installs())
	})
	t.Run("grant, unmarked", func(t *testing.T) {
		a := newChatAsker(t)
		a.tick = func(time.Duration) {
			_, err := a.d.Exec(`UPDATE agent_actions SET status = 'approved', args_json = json_set(args_json, '$.answer', json(?))`, grantAnswer(optSaved, ""))
			require.NoError(t, err)
		}
		_, err := a.ask(ctx, "example.com")
		requireWireCode(t, err, browserwire.CodeNoGrant)
		assert.Zero(t, a.installs())
	})
	t.Run("sign-in", func(t *testing.T) {
		a, _ := signinChat(t)
		_, err := a.login(ctx)
		require.NoError(t, err)
		a.approveSignin(t, `{"answer":`+doneAnswer+`,"answered_by":"watchman"}`)
		_, err = a.login(ctx)
		requireWireCode(t, err, browserwire.CodeFailed)
		assert.Contains(t, err.Error(), "not answered by the owner")
		assert.Zero(t, a.logins(t))
		assert.NotContains(t, a.desk.Cmds(), browserwire.CmdCookies)
	})
}

// A card takes an answer and nothing else, and no answer that grants nothing.
func TestAnswerCard(t *testing.T) {
	stored := json.RawMessage(`{"hosts":["example.com"],"reason":"x","instance_key":"chat:1"}`)
	for name, tc := range map[string]struct{ tool, patch, says string }{
		"no answer":         {db.BrowserGrantCardTool, `{}`, "pick one"},
		"edited hosts":      {db.BrowserGrantCardTool, `{"hosts":["example.net"]}`, "takes only an answer"},
		"dismissed":         {db.BrowserGrantCardTool, `{"answer":{"answers":[],"dismissed":true}}`, "reject the card"},
		"unknown option":    {db.BrowserGrantCardTool, `{"answer":` + grantAnswer("Maybe", "") + `}`, "unknown option"},
		"unknown answerer":  {db.BrowserGrantCardTool, `{"answer":` + grantAnswer(optNone, "") + `,"answered_by":"nobody"}`, "unknown"},
		"sign-in cancelled": {db.BrowserSigninCardTool, `{"answer":` + cancelAnswer + `}`, "reject the card"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := AnswerCard(tc.tool, stored, json.RawMessage(tc.patch))
			require.ErrorContains(t, err, tc.says)
		})
	}
	for tool, answer := range map[string]string{db.BrowserGrantCardTool: grantAnswer("", "example.net"), db.BrowserSigninCardTool: doneAnswer} {
		got, err := AnswerCard(tool, stored, json.RawMessage(`{"answer":`+answer+`}`))
		require.NoError(t, err)
		assert.JSONEq(t, `{"hosts":["example.com"],"reason":"x","instance_key":"chat:1","answered_by":"owner","answer":`+answer+`}`, string(got))
		require.NoError(t, CardAnswered(tool, got))
		require.Error(t, CardAnswered(tool, stored), "a bare approve")
	}
}

// signinChat is a chat with a grant for example.com and a sign-in panel.
func signinChat(t *testing.T) (*asker, *panel) {
	t.Helper()
	a := newChatAsker(t)
	a.tick = func(time.Duration) { a.approve(t, `{"answer":`+grantAnswer(optNone, "")+`}`) }
	_, err := a.ask(context.Background(), "example.com", "example.net")
	require.NoError(t, err)
	a.deps.SigninCard = ChatSigninCard(a.d)
	return a, a.signinPanel(t)
}

func (a *asker) login(ctx context.Context) (Result, error) {
	return Run(ctx, a.deps, a.caller(), VerbLogin, VerbArgs{Host: "example.com"})
}

func (a *asker) signinCard(t *testing.T) *db.AgentAction {
	t.Helper()
	var id int64
	require.NoError(t, a.d.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM agent_actions WHERE tool = 'browser_signin'`).Scan(&id))
	card, err := a.d.GetAgentAction(id)
	require.NoError(t, err)
	require.NotNil(t, card)
	return card
}

func (a *asker) approveSignin(t *testing.T, patch string) {
	t.Helper()
	card := a.signinCard(t)
	args, err := AnswerCard(card.Tool, json.RawMessage(card.ArgsJSON), json.RawMessage(patch))
	require.NoError(t, err)
	ok, err := a.d.ApproveAgentActionWithArgs(card.ID, card.ArgsJSON, string(args))
	require.NoError(t, err)
	require.True(t, ok)
}

func TestBrowserLogin_ChatCard(t *testing.T) {
	ctx := context.Background()
	t.Run("done", func(t *testing.T) {
		a, _ := signinChat(t)
		a.desk.Answer(browserwire.CmdCookies, []Cookie{{Name: "sid", Value: "x", Domain: ".example.com", Path: "/"}})
		res, err := a.login(ctx)
		require.NoError(t, err)
		card := a.signinCard(t)
		assert.Equal(t, fmt.Sprintf("action:%d", card.ID), res.Ref)
		assert.Equal(t, "pending", card.Status)
		res, err = a.login(ctx)
		require.NoError(t, err)
		assert.Equal(t, LoginPending, res.State)
		assert.Equal(t, card.ID, a.signinCard(t).ID, "one card")
		a.approveSignin(t, `{"answer":`+doneAnswer+`}`)
		res, err = a.login(ctx)
		require.NoError(t, err)
		assert.Equal(t, LoginDone, res.State)
		assert.Equal(t, 1, a.logins(t))
	})
	t.Run("rejected", func(t *testing.T) {
		a, _ := signinChat(t)
		_, err := a.login(ctx)
		require.NoError(t, err)
		_, err = a.d.RejectAgentAction(a.signinCard(t).ID, []string{"pending"})
		require.NoError(t, err)
		res, err := a.login(ctx)
		require.NoError(t, err)
		assert.Equal(t, LoginCancelled, res.State)
		assert.Zero(t, a.logins(t))
	})
	t.Run("cancelled in the panel", func(t *testing.T) {
		a, p := signinChat(t)
		_, err := a.login(ctx)
		require.NoError(t, err)
		p.set(panelCancelled)
		res, err := a.login(ctx)
		require.NoError(t, err)
		assert.Equal(t, LoginCancelled, res.State)
		assert.Equal(t, "failed", a.signinCard(t).Status, "the card does not wait for nothing")
	})
	t.Run("the panel did not open", func(t *testing.T) {
		a, _ := signinChat(t)
		a.desk.On(browserwire.CmdLoginOpen, func(json.RawMessage) (any, *browserwire.Error) {
			return nil, &browserwire.Error{Code: browserwire.CodeFailed, Message: "no window"}
		})
		_, err := a.login(ctx)
		require.Error(t, err)
		assert.Equal(t, "failed", a.signinCard(t).Status)
	})
	t.Run("another sign-in is open", func(t *testing.T) {
		a, p := signinChat(t)
		a.desk.On(browserwire.CmdLoginOpen, func(json.RawMessage) (any, *browserwire.Error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.state, p.host, p.ref = panelOpen, "example.net", "action:9999"
			return map[string]string{"host": p.host, "ref": p.ref}, nil
		})
		_, err := a.login(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "example.net")
		assert.Equal(t, "failed", a.signinCard(t).Status, "the loser takes its card back")
	})
	t.Run("left by a restarted Watchtower", func(t *testing.T) {
		a, p := signinChat(t)
		_, err := a.login(ctx)
		require.NoError(t, err)
		left := a.signinCard(t).ID
		p.mu.Lock()
		p.state, p.host, p.ref = "none", "", ""
		p.mu.Unlock()
		res, err := a.login(ctx)
		require.NoError(t, err)
		assert.Equal(t, fmt.Sprintf("action:%d", left), res.Ref)
	})
}
