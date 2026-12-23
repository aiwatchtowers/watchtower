package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/policy"
	"watchtower/internal/tools"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
	"watchtower/internal/watchmangoal"
)

var inboxNow = time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)

// actCall is one inbox.act that reached the fake tower's writer.
type actCall struct {
	origin tower.Origin
	req    api.ActRequest
}

// fakeAct is a tower registry with inbox.act registered as the real one is
// (its idempotency and grant by verb) over a writer that records each call
// and answers ok.
type fakeAct struct {
	mu    sync.Mutex
	calls []actCall
}

func (f *fakeAct) register(_ *db.DB, r *tower.Registry) {
	tower.Register(r, "inbox.act", func(_ context.Context, c *tower.Ctx, req api.ActRequest) (api.ActResult, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, actCall{origin: c.Origin, req: req})
		return api.ActResult{Already: false, RunID: 7}, nil
	}, tower.Spec{IdempotentFor: inboxfeed.ActIdempotent, GrantFor: inboxfeed.ActGrant})
}

func (f *fakeAct) taken() []actCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// newInboxEnv is an env whose handlers call a tower over its database with
// the commands register adds.
func newInboxEnv(t *testing.T, register func(*db.DB, *tower.Registry)) *env {
	t.Helper()
	e := &env{t: t, db: db.OpenTestDB(t), port: newFakePort(), disp: actions.NewDispatcher()}
	st, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e.store = st
	e.device = secure.ID{0x0c, 0x0d}
	var r tower.Registry
	register(e.db, &r)
	tw := tower.New(e.db, tower.Options{Registry: &r, Now: func() time.Time { return inboxNow }, Sentence: inboxfeed.FaultSentence})
	e.h = Register(e.disp, Deps{DB: e.db, Store: st, Sessions: e.port, Tower: tw})
	return e
}

// linkGrants links the env's phone with the typing and permissions grants
// given.
func (e *env) linkGrants(typing, permissions bool) {
	e.t.Helper()
	err := e.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		return state.LinkDevice(tx, state.Device{
			ID: e.device.String(), Name: "phone", Scope: "private", LinkedAt: time.Now(),
			TypingAllowed: typing, PermissionsAllowed: permissions,
		})
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

var inboxRequestSeq atomic.Int64

// actRequest is an inbox_act action carrying the generated ActRequest.
func (e *env) actRequest(target string, verb api.ActVerb, p api.ActParams) actions.Request {
	e.t.Helper()
	b, err := json.Marshal(api.ActRequest{
		WriteParams: api.WriteParams{RequestID: fmt.Sprintf("00000000-0000-4000-8000-%012d", inboxRequestSeq.Add(1))},
		Target:      target, Verb: verb, Params: p,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	var params map[string]any
	if err := json.Unmarshal(b, &params); err != nil {
		e.t.Fatal(err)
	}
	return e.request(inboxActKind, nil, params)
}

// TestInboxActForwardsPressID is a guard (#3277): a press_id in the action's
// params reaches the tower unchanged.
func TestInboxActForwardsPressID(t *testing.T) {
	const pressID = "6f1c2d3e-0000-4000-8000-0000000000aa"
	f := &fakeAct{}
	e := newInboxEnv(t, f.register)
	e.linkGrants(true, true)
	b, err := json.Marshal(api.ActRequest{
		WriteParams: api.WriteParams{RequestID: "00000000-0000-4000-8000-0000000000f1", PressID: pressID},
		Target:      "o1", Verb: api.ActDone, Params: api.ActParams{ContentHash: "h1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var params map[string]any
	if err := json.Unmarshal(b, &params); err != nil {
		t.Fatal(err)
	}
	wantOutcome(t, e.h.inboxAct(context.Background(), e.request(inboxActKind, nil, params)), wire.StatusApplied, "")
	calls := f.taken()
	if len(calls) != 1 || calls[0].req.PressID != pressID {
		t.Fatalf("calls %+v, want one with press_id %q", calls, pressID)
	}
}

// everyVerb is one call of each inbox.act verb (and each approval verb).
var everyVerb = []struct {
	name   string
	target string
	verb   api.ActVerb
	params api.ActParams
}{
	{"read", "o1", api.ActRead, api.ActParams{ContentHash: "h1"}},
	{"done", "o1", api.ActDone, api.ActParams{ContentHash: "h1"}},
	{"dismiss", "o1", api.ActDismiss, api.ActParams{ContentHash: "h1"}},
	{"press_reply", "o1", api.ActPress, api.ActParams{ContentHash: "h1", Index: ptr(0), ActionKind: "reply"}},
	{"press_target", "o1", api.ActPress, api.ActParams{ContentHash: "h1", Index: ptr(1), ActionKind: "target"}},
	{"run_now", "o1", api.ActRunNow, api.ActParams{}},
	{"ref_done", "tracks", api.ActRef, api.ActParams{RefKind: api.RefTrack, RefID: 1, RefVerb: api.RefDone}},
	{"ref_make_task", "tracks", api.ActRef, api.ActParams{RefKind: api.RefTrack, RefID: 1, RefVerb: api.RefMakeTask, EventID: 2}},
	{"reply_propose", "messages", api.ActReplyPropose, api.ActParams{RefKind: api.RefInboxItem, RefID: 1, Text: "On it"}},
	{"approval_approve", "a1", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalApprove, ArgsSHA256: "s"}},
	{"approval_reject", "a1", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalReject}},
	{"approval_retry", "a1", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalRetry}},
	{"approval_dismiss", "a1", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalDismiss}},
}

func ptr[T any](v T) *T { return &v }

// TestInboxAct_PerVerb: with every grant, each verb reaches the tower's
// writer once, as the hub with the phone's device, and answers applied with
// the act's result.
func TestInboxAct_PerVerb(t *testing.T) {
	for _, v := range everyVerb {
		t.Run(v.name, func(t *testing.T) {
			f := &fakeAct{}
			e := newInboxEnv(t, f.register)
			e.linkGrants(true, true)
			r := e.actRequest(v.target, v.verb, v.params)
			out := e.h.inboxAct(context.Background(), r)
			wantOutcome(t, out, wire.StatusApplied, "")
			calls := f.taken()
			if len(calls) != 1 {
				t.Fatalf("%d writer calls, want 1", len(calls))
			}
			c := calls[0]
			if c.origin.Transport != "hub" || c.origin.Device != e.device.String() || c.origin.Desktop != nil {
				t.Errorf("origin %+v, want the hub with the phone", c.origin)
			}
			if c.req.Verb != v.verb || c.req.Target != v.target {
				t.Errorf("request %+v", c.req)
			}
			if out.Result["run_id"] != float64(7) {
				t.Errorf("result %v, want the act's result", out.Result)
			}
		})
	}
}

// approvalEnv is an env over the real inbox.act with one pending proposal #1
// of a fake tool; applies run when the test calls them.
func approvalEnv(t *testing.T) (*env, *[]func()) {
	t.Helper()
	var later []func()
	e := newInboxEnv(t, func(d *db.DB, r *tower.Registry) {
		reg := tools.New(d)
		if err := reg.Register(approvalTool(t)); err != nil {
			t.Fatal(err)
		}
		inboxfeed.RegisterAct(r, inboxfeed.ActDeps{Registry: reg, Background: func(fn func()) { later = append(later, fn) }})
	})
	e.exec(`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at)
		VALUES (1, 'fake', '{"text":"hello"}', 'r', 'pending', '2026-11-16T09:00:00Z')`)
	return e, &later
}

// approvalTool is a write tool named fake whose apply answers at once.
func approvalTool(t *testing.T) *tools.Tool {
	t.Helper()
	schema, err := jsonschema.For[struct {
		Text string `json:"text"`
	}](nil)
	if err != nil {
		t.Fatal(err)
	}
	return &tools.Tool{
		Name: "fake", Description: "test tool", InputSchema: schema, Access: tools.AccessWrite,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Revise: func(_ context.Context, _ *db.DB, _, patch json.RawMessage) (json.RawMessage, error) {
			return patch, nil
		},
		Execute: func(context.Context, *db.DB, tools.Call) (any, error) { return map[string]any{"ok": true}, nil },
	}
}

func approveRequest(e *env, args string) actions.Request {
	return e.actRequest("a1", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalApprove, ArgsSHA256: tools.ArgsSHA256(args)})
}

// TestInboxAct_ApproveNeedsPermissions: an approve from a phone without the
// permissions grant is refused before the tower and the proposal stays
// pending; with it, the hub decides and the tool runs in the background.
func TestInboxAct_ApproveNeedsPermissions(t *testing.T) {
	e, later := approvalEnv(t)
	e.linkGrants(true, false)
	out := e.h.inboxAct(context.Background(), approveRequest(e, `{"text":"hello"}`))
	wantOutcome(t, out, wire.StatusFailed, reasonDeviceNotAllowed)
	if out.Message != inboxPermissionsNotAllowedMsg {
		t.Errorf("message %q", out.Message)
	}
	if s := e.scalar(`SELECT status FROM agent_actions WHERE id = 1`); s != "pending" {
		t.Fatalf("row %s, want pending", s)
	}
	if n := e.count(`SELECT COUNT(*) FROM tower_requests`); n != 0 {
		t.Fatalf("%d ledger rows: the refusal reached the tower", n)
	}

	e.linkGrants(true, true)
	out = e.h.inboxAct(context.Background(), approveRequest(e, `{"text":"hello"}`))
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["status"] != "applying" {
		t.Fatalf("result %v, want applying", out.Result)
	}
	if len(*later) != 1 {
		t.Fatalf("%d background runs, want 1", len(*later))
	}
	(*later)[0]()
	if s := e.scalar(`SELECT status FROM agent_actions WHERE id = 1`); s != "applied" {
		t.Errorf("row %s, want applied", s)
	}
}

// TestInboxAct_ServerHostNamesTheAllowCommand: on a server hub the refusal
// names `watchtower hub allow` with the grant.
func TestInboxAct_ServerHostNamesTheAllowCommand(t *testing.T) {
	f := &fakeAct{}
	e := newInboxEnv(t, f.register)
	e.h.d.ServerHost = true
	e.linkGrants(false, false)
	out := e.h.inboxAct(context.Background(), e.actRequest("messages", api.ActReplyPropose,
		api.ActParams{RefKind: api.RefInboxItem, RefID: 1, Text: "ok"}))
	want := inboxTypingNotAllowedMsg + serverAllowSteps(e.device, "typing")
	if out.Message != want {
		t.Fatalf("message %q, want %q", out.Message, want)
	}
}

// TestInboxAct_ApproveWithStaleArgsIsArgsChanged: a proposal changed on the
// Mac is refused args_changed: failed conflict with the tower's sentence and
// its code.
func TestInboxAct_ApproveWithStaleArgsIsArgsChanged(t *testing.T) {
	e, _ := approvalEnv(t)
	e.linkGrants(true, true)
	out := e.h.inboxAct(context.Background(), approveRequest(e, `{"text":"other"}`))
	wantOutcome(t, out, wire.StatusFailed, reasonConflict)
	if out.Result["code"] != "args_changed" {
		t.Errorf("result %v, want code args_changed", out.Result)
	}
	if out.Message != "This proposal changed on the Mac — look again before approving." {
		t.Errorf("message %q", out.Message)
	}
	if s := e.scalar(`SELECT status FROM agent_actions WHERE id = 1`); s != "pending" {
		t.Errorf("row %s, want pending", s)
	}
}

// TestInboxAct_PatchIsRefusedFromThePhone: the Mac's Edit… is the Mac's: a
// patch from the phone is not_permitted and nothing is decided.
func TestInboxAct_PatchIsRefusedFromThePhone(t *testing.T) {
	e, later := approvalEnv(t)
	e.linkGrants(true, true)
	out := e.h.inboxAct(context.Background(), e.actRequest("a1", api.ActApproval, api.ActParams{
		ApprovalVerb: api.ApprovalApprove, ArgsSHA256: tools.ArgsSHA256(`{"text":"hello"}`),
		Patch: json.RawMessage(`{"text":"edited"}`),
	}))
	wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
	if out.Result["code"] != "not_permitted" {
		t.Errorf("result %v", out.Result)
	}
	if s := e.scalar(`SELECT status FROM agent_actions WHERE id = 1`); s != "pending" || len(*later) != 0 {
		t.Errorf("row %s, %d runs: the patch was decided", s, len(*later))
	}
}

// TestInboxAct_ReplyNeedsTyping: a Reply press and reply_propose need the
// typing grant; permissions alone is not enough.
func TestInboxAct_ReplyNeedsTyping(t *testing.T) {
	for _, v := range everyVerb {
		if v.name != "press_reply" && v.name != "reply_propose" {
			continue
		}
		t.Run(v.name, func(t *testing.T) {
			f := &fakeAct{}
			e := newInboxEnv(t, f.register)
			e.linkGrants(false, true)
			out := e.h.inboxAct(context.Background(), e.actRequest(v.target, v.verb, v.params))
			wantOutcome(t, out, wire.StatusFailed, reasonDeviceNotAllowed)
			if out.Message != inboxTypingNotAllowedMsg || len(f.taken()) != 0 {
				t.Fatalf("message %q, %d writer calls", out.Message, len(f.taken()))
			}
		})
	}
}

// TestInboxAct_OtherVerbsNeedNoGrant: a phone with no grant still reads,
// marks done, dismisses, runs now, acts on a ref (not make_task) and
// rejects; every owner gesture needs its grant (ask #1349).
func TestInboxAct_OtherVerbsNeedNoGrant(t *testing.T) {
	needs := map[string]bool{
		"press_reply": true, "press_target": true, "ref_make_task": true, "reply_propose": true,
		"approval_approve": true, "approval_retry": true, "approval_dismiss": true,
	}
	for _, v := range everyVerb {
		t.Run(v.name, func(t *testing.T) {
			f := &fakeAct{}
			e := newInboxEnv(t, f.register)
			e.linkGrants(false, false)
			out := e.h.inboxAct(context.Background(), e.actRequest(v.target, v.verb, v.params))
			if needs[v.name] {
				wantOutcome(t, out, wire.StatusFailed, reasonDeviceNotAllowed)
				return
			}
			wantOutcome(t, out, wire.StatusApplied, "")
			if len(f.taken()) != 1 {
				t.Fatalf("%d writer calls", len(f.taken()))
			}
		})
	}
}

// TestInboxAct_PolicyKeepsTheInboxOnTheMac (POLICY-03): under workbench_only
// no Inbox write runs from the phone.
func TestInboxAct_PolicyKeepsTheInboxOnTheMac(t *testing.T) {
	f := &fakeAct{}
	e := newInboxEnv(t, f.register)
	e.h.d.Policy = func() string { return policy.MobileWorkbenchOnly }
	e.linkGrants(true, true)
	out := e.h.inboxAct(context.Background(), e.actRequest("o1", api.ActRead, api.ActParams{ContentHash: "h1"}))
	wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
	if out.Message != inboxPolicyMsg || len(f.taken()) != 0 {
		t.Fatalf("message %q, %d writer calls", out.Message, len(f.taken()))
	}
}

// TestInboxAct_NoTowerIsNotSupported: a hub without the daemon's tower
// refuses the kind.
func TestInboxAct_NoTowerIsNotSupported(t *testing.T) {
	e := newEnv(t)
	out := e.h.inboxAct(context.Background(), e.actRequest("o1", api.ActRead, api.ActParams{}))
	wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
}

// TestInboxAct_UnreadableParamsAreInvalid: params that are no ActRequest
// never reach the tower.
func TestInboxAct_UnreadableParamsAreInvalid(t *testing.T) {
	f := &fakeAct{}
	e := newInboxEnv(t, f.register)
	e.linkGrants(true, true)
	out := e.h.inboxAct(context.Background(), e.request(inboxActKind, nil, map[string]any{"verb": 3}))
	wantOutcome(t, out, wire.StatusFailed, reasonInvalidParams)
	if len(f.taken()) != 0 {
		t.Fatal("unreadable params reached the writer")
	}
}

// TestInboxAct_NudgesInboxKinds: an applied inbox_act refreshes the cards,
// the folders' counts and the past brief days (a day read on the phone).
func TestInboxAct_NudgesInboxKinds(t *testing.T) {
	if got := inboxActOptions().Nudges; !slices.Equal(got, []string{"inbox_card", "inbox_folder", "inbox_brief_day"}) {
		t.Fatalf("nudges %v", got)
	}
}

// TestInboxActIdempotencyMatchesTheContract pins inbox_act's idempotency
// and grant per verb to the shared contract fixture's inbox_act_idempotency
// section (the phone reads the same rows): the dispatcher claims exactly
// the non-idempotent ones, and every verb is listed.
func TestInboxActIdempotencyMatchesTheContract(t *testing.T) {
	raw, err := os.ReadFile("../../../../WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Rows []struct {
			Verb         api.ActVerb      `json:"verb"`
			ApprovalVerb api.ApprovalVerb `json:"approval_verb"`
			ActionKind   string           `json:"action_kind"`
			RefVerb      api.RefVerb      `json:"ref_verb"`
			Idempotent   bool             `json:"idempotent"`
			Grant        string           `json:"grant"`
		} `json:"inbox_act_idempotency"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	verbs, approvals := map[string]bool{}, map[string]bool{}
	claim := inboxActOptions().NonIdempotentFor
	for _, row := range f.Rows {
		params, err := json.Marshal(api.ActRequest{Target: "o1", Verb: row.Verb, Params: api.ActParams{
			ApprovalVerb: row.ApprovalVerb, ActionKind: row.ActionKind, RefVerb: row.RefVerb,
		}})
		if err != nil {
			t.Fatal(err)
		}
		idem, err := inboxfeed.ActIdempotent(params)
		if err != nil || idem != row.Idempotent || claim(params) == row.Idempotent {
			t.Errorf("%+v: idempotent %v (%v), claimed %v", row, idem, err, claim(params))
		}
		if grant, err := inboxfeed.ActGrant(params); err != nil || grant != row.Grant {
			t.Errorf("%+v: grant %q (%v)", row, grant, err)
		}
		verbs[string(row.Verb)] = true
		if row.ApprovalVerb != "" {
			approvals[string(row.ApprovalVerb)] = true
		}
	}
	for _, v := range api.ActVerb("").EnumValues() {
		if !verbs[v] {
			t.Errorf("verb %s is not in the contract", v)
		}
	}
	for _, v := range api.ApprovalVerb("").EnumValues() {
		if !approvals[v] {
			t.Errorf("approval verb %s is not in the contract", v)
		}
	}
}

// #2570: a failed answer the handlers write without a sentence of their own
// still carries one.
func TestHandlerFailuresWithoutASentenceCarryOne(t *testing.T) {
	for _, reason := range []string{reasonWriteFailed, reasonNotSupported, "unsupported_in_poc", reasonOutcomeUnknown, reasonNotFound} {
		if o := failed(reason, ""); o.Message == "" {
			t.Errorf("failed(%q, \"\") carries no message", reason)
		}
	}
}

// inboxEnvAnswering is an env whose tower answers every inbox.act with h.
func inboxEnvAnswering[Resp any](t *testing.T, h func() (Resp, error)) *env {
	t.Helper()
	e := newInboxEnv(t, func(_ *db.DB, r *tower.Registry) {
		tower.Register(r, "inbox.act", func(context.Context, *tower.Ctx, api.ActRequest) (Resp, error) { return h() },
			tower.Spec{IdempotentFor: inboxfeed.ActIdempotent, GrantFor: inboxfeed.ActGrant})
	})
	e.linkGrants(true, true)
	return e
}

// #2570: the tower did the act but its result does not read: unknown, never a
// refusal the phone would offer to send again.
func TestInboxAct_AnUnreadableResultIsUnknown(t *testing.T) {
	e := inboxEnvAnswering(t, func() ([]int, error) { return []int{1}, nil })
	out := e.h.inboxAct(context.Background(), e.actRequest("o1", api.ActRead, api.ActParams{}))
	wantOutcome(t, out, wire.StatusFailed, reasonOutcomeUnknown)
	wantMessage(t, out, inboxUnknownMsg)
}

// #2683: a Run Now that carries start form values needs automation_run's
// grants (typing and starting sessions); one without values needs none
// (TestInboxAct_OtherVerbsNeedNoGrant).
func TestInboxAct_RunNowWithInputNeedsTheStartGrant(t *testing.T) {
	input := api.ActParams{Input: json.RawMessage(`{"project":"OPS"}`)}
	f := &fakeAct{}
	e := newInboxEnv(t, f.register)
	e.linkGrants(true, true)
	out := e.h.inboxAct(context.Background(), e.actRequest("o1", api.ActRunNow, input))
	wantOutcome(t, out, wire.StatusFailed, reasonDeviceNotAllowed)
	wantMessage(t, out, automationNotAllowedLead+macStartAllowStep)
	if len(f.taken()) != 0 {
		t.Fatalf("%d writer calls, want none", len(f.taken()))
	}

	f = &fakeAct{}
	e = newInboxEnv(t, f.register)
	e.linkDevice(true, true, true)
	wantOutcome(t, e.h.inboxAct(context.Background(), e.actRequest("o1", api.ActRunNow, input)), wire.StatusApplied, "")
	if calls := f.taken(); len(calls) != 1 || string(calls[0].req.Params.Input) != `{"project":"OPS"}` {
		t.Fatalf("writer calls %+v, want the run with its input", calls)
	}
}

// #2683: the phone's start form values reach the tower as sent — 3,000 &
// in a textarea stay 3,000 bytes, never HTML-escaped to 18,000 (over the
// 16 KiB values limit).
func TestInboxAct_RunNowInputIsNotHTMLEscaped(t *testing.T) {
	f := &fakeAct{}
	e := newInboxEnv(t, f.register)
	e.linkDevice(true, true, true)
	input := `{"note":"` + strings.Repeat("&", 3000) + `<>"}`
	r := e.request(inboxActKind, nil, map[string]any{})
	r.Action.Params = map[string]json.RawMessage{
		"request_id": json.RawMessage(fmt.Sprintf(`"00000000-0000-4000-8000-%012d"`, inboxRequestSeq.Add(1))),
		"target":     json.RawMessage(`"o1"`),
		"verb":       json.RawMessage(`"run_now"`),
		"params":     json.RawMessage(`{"input":` + input + `}`),
	}
	wantOutcome(t, e.h.inboxAct(context.Background(), r), wire.StatusApplied, "")
	calls := f.taken()
	if len(calls) != 1 || string(calls[0].req.Params.Input) != input {
		t.Fatalf("the tower got %d calls; want the %d bytes sent", len(calls), len(input))
	}
}

// #2570: a tower refusal without a sentence is a plain refusal, not "update it".
func TestInboxAct_ARefusalWithoutASentenceSaysRefused(t *testing.T) {
	e := inboxEnvAnswering(t, func() (api.ActResult, error) { return api.ActResult{}, tower.Refuse(api.CodeNotPermitted, "") })
	out := e.h.inboxAct(context.Background(), e.actRequest("o1", api.ActRead, api.ActParams{}))
	wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
	wantMessage(t, out, actions.RefusedMessage)
}

// watchmanCards is an env over the real inbox.act with the Watchman chat's
// three tools and two goal chats: conversation 74 on target 72 and 84 on
// target 82, each with one session handed over (73, 83). The owner's trust
// for the three tools is ask, so each call files a card (ask #2543 lets them
// act at once otherwise); typed records the lines the sender queued.
type watchmanCards struct {
	*env
	reg   *tools.Registry
	typed []string
}

func newWatchmanCards(t *testing.T) *watchmanCards {
	t.Helper()
	w := &watchmanCards{}
	w.env = newInboxEnv(t, func(d *db.DB, r *tower.Registry) {
		w.reg = tools.New(d)
		for _, tool := range watchmangoal.ChatTools(watchmangoal.ChatDeps{
			SendLine: func(_ context.Context, _ *db.DB, _, _, _ int64, line string) (int64, error) {
				w.typed = append(w.typed, line)
				return int64(len(w.typed)), nil
			},
		}) {
			if err := w.reg.Register(tool); err != nil {
				t.Fatal(err)
			}
		}
		inboxfeed.RegisterAct(r, inboxfeed.ActDeps{Registry: w.reg, Background: func(fn func()) { fn() }})
	})
	w.exec(`UPDATE tool_trust SET trust = 'ask' WHERE surface = 'watchman' AND tool LIKE 'watchman\_%' ESCAPE '\'`)
	w.exec(`INSERT INTO projects (id, name, folder_path) VALUES (71, 'acme', '/tmp/acme')`)
	for _, base := range []int{70, 80} {
		w.exec(`INSERT INTO targets (id, text, level, period_start, period_end, project_id) VALUES (?, 'Ship', 'day', '2026-12-10', '2026-12-10', 71)`, base+2)
		w.exec(`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, claude_session_id, target_id)
			VALUES (?, 71, 'claude', 'New session', '/tmp/acme', ?, ?)`, base+3, fmt.Sprintf("uuid-%d", base), base+2)
		w.exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', ?, '2026-12-10T09:00:00Z', 'cli')`, base+3)
		w.exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at) VALUES (?, 'c', ?, ?, 1, 1)`,
			base+4, db.WatchmanGoalContextType, strconv.Itoa(base+2))
	}
	return w
}

// propose files tool's card in conversation conv (74 or 84) and returns the
// card's id and its args' digest.
func (w *watchmanCards) propose(conv int64, tool, args string) (card, sum string) {
	w.t.Helper()
	rc, err := w.reg.Propose(context.Background(), tool, json.RawMessage(args), tools.Binding{Surface: tools.SurfaceWatchman,
		ConversationID: conv, TurnID: "t1", ContextType: db.WatchmanGoalContextType, ContextID: strconv.FormatInt(conv-2, 10),
		TurnGate: func(string, json.RawMessage) error { return nil }})
	if err != nil {
		w.t.Fatal(err)
	}
	return fmt.Sprintf("a%d", rc.ActionID), tools.ArgsSHA256(w.scalar(fmt.Sprintf(`SELECT args_json FROM agent_actions WHERE id = %d`, rc.ActionID)))
}

func (w *watchmanCards) status(card string) string {
	return w.scalar(`SELECT status FROM agent_actions WHERE id = ` + card[1:])
}

func (w *watchmanCards) approve(card, sum string) actions.Request {
	return w.actRequest(card, api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalApprove, ArgsSHA256: sum})
}

const (
	watchmanLineArgs = `{"session_id":73,"text":"Run the tests","reason":"r"}`
	watchmanGoalArgs = `{"target_id":72,"goal":"Ship it","criteria":["Tests pass"],"revision":0,"reason":"r"}`
)

// TestInboxAct_WatchmanChatRowNeedsPermissions: without the permissions grant
// every verb that could run or close a Watchman chat's card is refused before
// the tower and nothing is typed; with it, the approve types the line.
func TestInboxAct_WatchmanChatRowNeedsPermissions(t *testing.T) {
	w := newWatchmanCards(t)
	card, sum := w.propose(74, "watchman_agent_line", watchmanLineArgs)

	w.linkGrants(true, false)
	for _, p := range []api.ActParams{{ApprovalVerb: api.ApprovalApprove, ArgsSHA256: sum}, {ApprovalVerb: api.ApprovalRetry}, {ApprovalVerb: api.ApprovalDismiss}} {
		out := w.h.inboxAct(context.Background(), w.actRequest(card, api.ActApproval, p))
		wantOutcome(t, out, wire.StatusFailed, reasonDeviceNotAllowed)
	}
	if s := w.status(card); s != "pending" || len(w.typed) != 0 || w.count(`SELECT COUNT(*) FROM tower_requests`) != 0 {
		t.Fatalf("row %s, typed %v: the refusal reached the tower", s, w.typed)
	}

	w.linkGrants(true, true)
	wantOutcome(t, w.h.inboxAct(context.Background(), w.approve(card, sum)), wire.StatusApplied, "")
	if s := w.status(card); s != "applied" || len(w.typed) != 1 {
		t.Fatalf("row %s, typed %v, want the line typed once", s, w.typed)
	}
}

// TestInboxAct_WatchmanChatCardRunsOnce: a redelivered approve and a second
// one (another phone's) change nothing: the line is typed once and the goal
// written once.
func TestInboxAct_WatchmanChatCardRunsOnce(t *testing.T) {
	w := newWatchmanCards(t)
	w.linkGrants(false, true)
	for tool, args := range map[string]string{"watchman_agent_line": watchmanLineArgs, "watchman_goal_set": watchmanGoalArgs} {
		card, sum := w.propose(74, tool, args)
		first := w.approve(card, sum)
		for _, r := range []actions.Request{first, first, w.approve(card, sum)} {
			wantOutcome(t, w.h.inboxAct(context.Background(), r), wire.StatusApplied, "")
		}
		if s := w.status(card); s != "applied" {
			t.Fatalf("%s: row %s", tool, s)
		}
	}
	if rev := w.scalar(`SELECT revision FROM watchman_goals WHERE target_id = 72`); len(w.typed) != 1 || rev != "1" {
		t.Fatalf("typed %v, goal revision %s, want each once", w.typed, rev)
	}
}

// TestInboxAct_WatchmanChatApproveNeedsItsOwnDigest: an approve carries the
// digest of the card the phone drew: under the digest of another card (another
// session's line, or another tool's card) it is refused with args_changed, and
// every row stays pending.
func TestInboxAct_WatchmanChatApproveNeedsItsOwnDigest(t *testing.T) {
	w := newWatchmanCards(t)
	w.linkGrants(false, true)
	line, lineSum := w.propose(74, "watchman_agent_line", watchmanLineArgs)
	other, otherSum := w.propose(84, "watchman_agent_line", `{"session_id":83,"text":"Run the tests","reason":"r"}`)
	goal, goalSum := w.propose(74, "watchman_goal_set", watchmanGoalArgs)
	for _, r := range [][2]string{{other, lineSum}, {line, otherSum}, {goal, lineSum}, {line, goalSum}} {
		out := w.h.inboxAct(context.Background(), w.approve(r[0], r[1]))
		wantOutcome(t, out, wire.StatusFailed, reasonConflict)
		if out.Result["code"] != string(api.CodeArgsChanged) {
			t.Fatalf("result %v", out.Result)
		}
	}
	for _, card := range []string{line, other, goal} {
		if s := w.status(card); s != "pending" {
			t.Fatalf("%s is %s", card, s)
		}
	}
	if len(w.typed) != 0 || w.count(`SELECT COUNT(*) FROM watchman_goals`) != 0 {
		t.Fatalf("typed %v", w.typed)
	}
}
