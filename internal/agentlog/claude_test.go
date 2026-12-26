package agentlog

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlogdb"
)

func line(t *testing.T, m map[string]any) string {
	t.Helper()
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return string(b) + "\n"
}

func assistant(sid, uuid, msgID, req string, out int64, content ...map[string]any) map[string]any {
	if content == nil {
		content = []map[string]any{{"type": "text", "text": "SENTINEL-REPLY"}}
	}
	return map[string]any{"type": "assistant", "sessionId": sid, "uuid": uuid, "parentUuid": "p-" + uuid,
		"timestamp": "2026-10-01T10:00:00.000Z", "cwd": "/w/app", "gitBranch": "main", "requestId": req,
		"message": map[string]any{"id": msgID, "model": "claude-opus-5-5", "role": "assistant", "content": content,
			"usage": map[string]any{"input_tokens": 10, "output_tokens": out, "cache_read_input_tokens": 100,
				"cache_creation_input_tokens": 50, "speed": "standard", "service_tier": "standard",
				"cache_creation": map[string]any{"ephemeral_5m_input_tokens": 20, "ephemeral_1h_input_tokens": 30}}}}
}

func parse(t *testing.T, s string, o ParseOptions) *ParseResult {
	t.Helper()
	if o.Path == "" {
		o.Path = "/h/.claude/projects/-w/s1.jsonl"
	}
	if o.Folder == "" {
		o.Folder = "/w"
	}
	r, err := ParseClaude(strings.NewReader(s), 0, o)
	require.NoError(t, err)
	return r
}

func TestParseClaude_StreamingChunksFoldIntoOneCall(t *testing.T) {
	s := line(t, assistant("s1", "u1", "m1", "r1", 5)) + line(t, assistant("s1", "u2", "m1", "r1", 42))
	r := parse(t, s, ParseOptions{})
	var calls []string
	for _, e := range r.Events {
		if e.Kind == "api_call" {
			calls = append(calls, e.Key)
			assert.Equal(t, int64(42), e.OutputTokens)
			assert.Equal(t, int64(20), e.CacheWrite5mTokens)
			assert.Equal(t, int64(30), e.CacheWrite1hTokens)
			assert.Equal(t, PriceVersion, e.PriceVersion)
			assert.False(t, e.CostEstimated)
		}
	}
	assert.Equal(t, []string{"m1:r1"}, calls)
}

func TestParseClaude_SessionMetaHomeIsFirstCWD(t *testing.T) {
	a := assistant("s1", "u1", "m1", "r1", 5)
	b := assistant("s1", "u2", "m2", "r2", 5)
	b["cwd"], b["timestamp"] = "/elsewhere", "2026-10-01T11:00:00.000Z"
	r := parse(t, line(t, a)+line(t, b), ParseOptions{})
	s := r.Sessions["s1"]
	require.NotNil(t, s)
	assert.Equal(t, "/w/app", s.HomeCWD)
	assert.Equal(t, "main", s.GitBranch)
	assert.Equal(t, "2026-10-01T10:00:00.000Z", s.StartedAt)
	assert.Equal(t, "2026-10-01T11:00:00.000Z", s.EndedAt)
}

func TestParseClaude_PartialLastLineNotConsumed(t *testing.T) {
	full := line(t, assistant("s1", "u1", "m1", "r1", 5))
	half := `{"type":"assistant","sessionId":"s1"`
	r := parse(t, full+half, ParseOptions{})
	assert.Equal(t, int64(len(full)), r.Consumed)
	assert.Len(t, r.Events, 1)
}

func TestParseClaude_UnknownTypesCountedSyntheticSkipped(t *testing.T) {
	syn := assistant("s1", "u9", "m9", "r9", 5)
	syn["message"].(map[string]any)["model"] = "<synthetic>"
	s := line(t, map[string]any{"type": "brand-new-record", "sessionId": "s1"}) + line(t, syn) + "not json\n"
	r := parse(t, s, ParseOptions{})
	assert.Equal(t, 1, r.Unknown["brand-new-record"])
	assert.Equal(t, 1, r.Unknown["<invalid>"])
	assert.Empty(t, r.Events)
}

func TestParseClaude_OwnerTurnCompactionAPIErrorPRLinkCost(t *testing.T) {
	s := line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "o1", "timestamp": "2026-10-01T09:59:00Z", "cwd": "/w",
		"promptId": "pr1", "message": map[string]any{"role": "user", "content": "SENTINEL-PROMPT"}}) +
		line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "o2", "isMeta": true, "timestamp": "2026-10-01T09:59:01Z",
			"message": map[string]any{"role": "user", "content": "meta"}}) +
		line(t, map[string]any{"type": "system", "subtype": "compact_boundary", "sessionId": "s1", "uuid": "c1", "timestamp": "2026-10-01T10:01:00Z"}) +
		line(t, map[string]any{"type": "assistant", "isApiErrorMessage": true, "sessionId": "s1", "uuid": "e1", "timestamp": "2026-10-01T10:02:00Z",
			"message": map[string]any{"model": "<synthetic>", "content": []any{}}}) +
		line(t, map[string]any{"type": "pr-link", "sessionId": "s1", "prUrl": "https://example.com/acme/app/pull/7", "prNumber": 7, "timestamp": "2026-10-01T10:03:00Z"}) +
		line(t, map[string]any{"type": "cost-state", "sessionId": "s1", "totalCostUSD": 1.5})
	r := parse(t, s, ParseOptions{})
	kinds := map[string]int{}
	for _, e := range r.Events {
		kinds[e.Kind]++
		if e.Kind == "owner_turn" {
			assert.Equal(t, "pr1", e.PromptID)
		}
		if e.Kind == "pr_link" {
			assert.Equal(t, "https://example.com/acme/app/pull/7", e.Target)
		}
	}
	assert.Equal(t, map[string]int{"owner_turn": 1, "compaction": 1, "api_error": 1, "pr_link": 1}, kinds)
	require.NotNil(t, r.Sessions["s1"].ReportedCostUSD)
	assert.InDelta(t, 1.5, *r.Sessions["s1"].ReportedCostUSD, 1e-9)
}

// storesNoTextFixture is a transcript of session s1 whose every text field
// carries a SENTINEL marker (AGENTLOG-01); the daily-history guard
// (TestAgentlog01_DailyRowsHoldNoText) reuses it through export_test.go.
func storesNoTextFixture(t *testing.T) string {
	t.Helper()
	return attachLine(t, "s1", "instructions", nil, "SENTINEL-CLAUDE-MD") +
		attachLine(t, "s1", "skill_listing", map[string]any{"names": []string{"review"}}, "SENTINEL-SKILL-DESCRIPTION") +
		attachLine(t, "s1", "hook_blocking_error", nil, "SENTINEL-HOOK") +
		attachLine(t, "s1", "SENTINEL-TYPE", nil, "x") +
		shapeLine(t, "s1", []map[string]any{{"type": "text", "text": "SENTINEL-SYSTEM"}}, []map[string]any{{"name": "SENTINEL-TOOL"}}) +
		line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "o1", "timestamp": "2026-10-01T09:59:00Z", "cwd": "/w",
			"message": map[string]any{"role": "user", "content": "SENTINEL-PROMPT"}}) + line(t, assistant("s1", "u1", "m1", "r1", 5,
		toolUse("t1", "Bash", map[string]any{"command": "cd /SENTINEL_DIR && make test SENTINEL_ARG"}))) +
		toolResultLine(t, "s1", "r1", "t1", "SENTINEL-OUTPUT exit code 1", true, nil) +
		line(t, map[string]any{"type": "system", "subtype": "compact_boundary", "sessionId": "s1", "uuid": "c1", "content": "SENTINEL-COMPACT",
			"compactMetadata": map[string]any{"trigger": "SENTINEL-TRIGGER", "preTokens": 10, "postTokens": 2}}) +
		line(t, map[string]any{"type": "assistant", "isApiErrorMessage": true, "apiErrorStatus": "SENTINEL-STATUS", "sessionId": "s1", "uuid": "e2",
			"message": map[string]any{"model": "<synthetic>", "content": []any{}}}) +
		line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "cs1", "isCompactSummary": true,
			"message": map[string]any{"role": "user", "content": "SENTINEL-SUMMARY"}}) +
		line(t, map[string]any{"type": "assistant", "isApiErrorMessage": true, "apiErrorStatus": 529, "sessionId": "s1", "uuid": "e1",
			"message": map[string]any{"model": "<synthetic>", "content": []map[string]any{{"type": "text", "text": "SENTINEL-API-ERROR"}}}}) +
		line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "i1", "message": map[string]any{"role": "user",
			"content": "[Request interrupted by user] SENTINEL-INTERRUPT"}}) +
		// #3171: inserts and the request's thinking policy keep only class names and counts.
		attachLine(t, "s1", "SENTINEL-INSERT-TYPE", map[string]any{"commandMode": "SENTINEL-MODE"}, "SENTINEL-INSERT") +
		attachLine(t, "s1", "queued_command", map[string]any{"commandMode": "SENTINEL-MODE"}, "SENTINEL-QUEUED") +
		metaLine(t, "s1", "mt1", "SENTINEL-META-REMINDER") +
		metaLine(t, "s1", "mt2", []map[string]any{{"type": "text", "text": "Another Claude session SENTINEL-TEAMMATE"}}) +
		requestLine(t, "s1", []map[string]any{{"type": "SENTINEL-EDIT", "keep": "SENTINEL-KEEP"}}) +
		line(t, assistant("s1", "u2", "m2", "r2", 5))
}

func TestParseClaude_StoresNoText(t *testing.T) {
	s := storesNoTextFixture(t)
	r := parse(t, s, ParseOptions{})
	require.NotEmpty(t, callsOf(r)[1].Inserts, "the inserts were measured")
	require.Equal(t, int64(len("SENTINEL-CLAUDE-MD")), partsOf(r)["s1//instructions"], "the rendered text was measured")
	require.NotEmpty(t, r.SkillListing)
	b, err := json.Marshal(r)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "SENTINEL")
}

func TestParseClaude_SessionlessRecordProducesNothing(t *testing.T) {
	a := assistant("", "u1", "m1", "r1", 5)
	delete(a, "sessionId")
	s := line(t, a) + line(t, map[string]any{"type": "user", "uuid": "o1", "message": map[string]any{"role": "user", "content": "hi"}})
	r := parse(t, s, ParseOptions{})
	assert.Empty(t, r.Events)
	assert.Empty(t, r.Sessions)
	assert.Equal(t, 2, r.Unknown["<no-session>"])
}

func TestParseClaude_UUIDLessRecordsKeepDistinctKeys(t *testing.T) {
	owner := func(text string) string {
		return line(t, map[string]any{"type": "user", "sessionId": "s1", "message": map[string]any{"role": "user", "content": text}})
	}
	compact := line(t, map[string]any{"type": "system", "subtype": "compact_boundary", "sessionId": "s1"})
	s := owner("one") + owner("two") + compact + compact
	r := parse(t, s, ParseOptions{})
	keys := map[string]bool{}
	for _, e := range r.Events {
		keys[e.Key] = true
	}
	require.Len(t, r.Events, 4)
	assert.Len(t, keys, 4, "uuid-less events must not share a key: %v", keys)
	assert.Equal(t, "owner_turn:/h/.claude/projects/-w/s1.jsonl:0", r.Events[0].Key)
}

func TestParseClaude_OwnerTurnTriggers(t *testing.T) {
	cases := []struct {
		content any
		want    string
	}{
		{"hello", "owner"},
		{"<task-notification>x</task-notification>", "notification"},
		{"<agent-message from=\"a\">x", "notification"},
		{"<system-reminder>x</system-reminder>", "hook"},
		{"Stop hook feedback: x", "hook"},
		{"\n  <task-notification>x</task-notification>", "notification"},
		{"\t<system-reminder>x", "hook"},
		{"<command-name>/foo</command-name>", "owner"},
		{[]map[string]any{{"type": "text", "text": "<task-notification>x"}}, "notification"},
		{[]map[string]any{{"type": "text", "text": "hi"}}, "owner"},
	}
	for i, c := range cases {
		s := line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "o1", "timestamp": "2026-10-01T09:59:00Z", "cwd": "/w",
			"message": map[string]any{"role": "user", "content": c.content}})
		r := parse(t, s, ParseOptions{})
		var got []string
		for _, e := range r.Events {
			if e.Kind == "owner_turn" {
				got = append(got, e.Trigger)
			}
		}
		assert.Equal(t, []string{c.want}, got, "case %d", i)
	}
}

func attachLine(t *testing.T, sid, typ string, extra map[string]any, contents ...string) string {
	t.Helper()
	a := map[string]any{"type": typ}
	for k, v := range extra {
		a[k] = v
	}
	rec := map[string]any{"type": "attachment", "sessionId": sid, "timestamp": "2026-10-01T09:00:00Z", "attachment": a}
	if contents != nil { // rendered sits at record level, next to attachment
		var rendered []map[string]any
		for _, c := range contents {
			rendered = append(rendered, map[string]any{"type": "text", "content": c})
		}
		rec["rendered"] = rendered
	}
	return line(t, rec)
}

func shapeLine(t *testing.T, sid string, system, tools any) string {
	t.Helper()
	return line(t, map[string]any{"type": "api-request-shape", "sessionId": sid, "shape": map[string]any{"system": system, "tools": tools}})
}

func jsonLen(t *testing.T, v any) int64 {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return int64(len(b))
}

func partsOf(r *ParseResult) map[string]int64 {
	got := map[string]int64{}
	for _, p := range r.ContextParts {
		got[p.SessionUUID+"/"+p.AgentID+"/"+p.Part] = p.Bytes
	}
	return got
}

func TestParseClaude_CompactionMeta(t *testing.T) {
	s := line(t, map[string]any{"type": "system", "subtype": "compact_boundary", "sessionId": "s1", "uuid": "c1",
		"timestamp": "2026-10-01T10:01:00Z", "content": "Conversation compacted",
		"compactMetadata": map[string]any{"trigger": "auto", "preTokens": 167000, "postTokens": 12000, "durationMs": 9000}}) +
		line(t, map[string]any{"type": "system", "subtype": "compact_boundary", "sessionId": "s1", "uuid": "c2"})
	r := parse(t, s, ParseOptions{})
	require.Len(t, r.Events, 2)
	e := r.Events[0]
	assert.Equal(t, "compaction", e.Kind)
	assert.Equal(t, "auto", e.Trigger)
	require.NotNil(t, e.PreTokens)
	require.NotNil(t, e.PostTokens)
	assert.Equal(t, int64(167000), *e.PreTokens)
	assert.Equal(t, int64(12000), *e.PostTokens)
	assert.Nil(t, r.Events[1].PreTokens, "no metadata = not measured")
	assert.Empty(t, r.Events[1].Trigger)
}

func TestParseClaude_InterruptIsOwnerTurn(t *testing.T) {
	s := line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "i1", "timestamp": "2026-10-01T09:59:00Z",
		"message": map[string]any{"role": "user", "content": "[Request interrupted by user]"}}) +
		line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "i2", "timestamp": "2026-10-01T09:59:01Z",
			"message": map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": "[Request interrupted by user for tool use]"}}}})
	r := parse(t, s, ParseOptions{})
	var got []string
	for _, e := range r.Events {
		got = append(got, e.Key+"/"+e.Kind+"/"+e.Trigger)
	}
	assert.Equal(t, []string{"owner_turn:i1/owner_turn/interrupt", "owner_turn:i2/owner_turn/interrupt"}, got)
}

func TestParseClaude_ContextPartsBeforeFirstCall(t *testing.T) {
	system := []map[string]any{{"type": "text", "text": "system prompt"}}
	tools := []map[string]any{{"name": "Bash"}, {"name": "Read"}}
	before := attachLine(t, "s1", "instructions", nil, "1234567890", "12345") +
		attachLine(t, "s1", "skill_listing", map[string]any{"names": []string{"a", "b"}}, "abcdef") +
		attachLine(t, "s1", "agent_listing_delta", nil, "xyz") +
		attachLine(t, "s1", "mcp_instructions_delta", nil, "mm") +
		attachLine(t, "s1", "deferred_tools_record", nil, "dddd") +
		attachLine(t, "s1", "deferred_tools_delta", nil, "d") +
		attachLine(t, "s1", "hook_success", nil, "hh") +
		attachLine(t, "s1", "hook_additional_context", nil, "h") +
		attachLine(t, "s1", "brand_new_kind", nil, "ooo") +
		attachLine(t, "s1", "instructions", nil) + // no rendered: 0 bytes
		shapeLine(t, "s1", system, tools)
	after := attachLine(t, "s1", "instructions", nil, "LATER-LATER-LATER") + shapeLine(t, "s1", system, append(tools, map[string]any{"name": "X"}))
	s := before + line(t, assistant("s1", "u1", "m1", "r1", 5)) + after + line(t, assistant("s1", "u2", "m2", "r2", 5))
	r := parse(t, s, ParseOptions{})
	assert.Equal(t, map[string]int64{"s1//instructions": 15, "s1//skills": 6, "s1//agents": 3, "s1//mcp": 2,
		"s1//deferred_tools": 5, "s1//hooks": 3, "s1//other": 3,
		"s1//system": jsonLen(t, system), "s1//tools": jsonLen(t, tools)}, partsOf(r))

	sub := parse(t, attachLine(t, "s1", "instructions", nil, "1234")+line(t, assistant("s1", "u1", "m9", "r9", 5)),
		ParseOptions{Path: "/h/.claude/projects/-w/s1/subagents/agent-a1.jsonl", Subagent: true, AgentID: "a1"})
	assert.Equal(t, map[string]int64{"s1/a1/instructions": 4}, partsOf(sub))

	// A lane whose first call is not in the read stores what it has so far.
	assert.Equal(t, map[string]int64{"s1//instructions": 15, "s1//skills": 6, "s1//agents": 3, "s1//mcp": 2,
		"s1//deferred_tools": 5, "s1//hooks": 3, "s1//other": 3,
		"s1//system": jsonLen(t, system), "s1//tools": jsonLen(t, tools)}, partsOf(parse(t, before, ParseOptions{})))

	// An incremental read without LaneBaseline tracks nothing.
	inc, err := ParseClaude(strings.NewReader(before), 100, ParseOptions{Path: "/h/.claude/projects/-w/s1.jsonl", Folder: "/w"})
	require.NoError(t, err)
	assert.Empty(t, inc.ContextParts)
}

// An incremental read continues a lane's baseline from the stored bytes until
// the lane's first API call, and adds nothing to a lane whose first call an
// earlier read stored.
func TestParseClaude_ContextPartsContinueIncremental(t *testing.T) {
	asked := map[string]int{}
	o := ParseOptions{Path: "/h/.claude/projects/-w/s1.jsonl", Folder: "/w",
		LaneBaseline: func(sid string) (bool, map[string]int64, error) {
			asked[sid]++
			if sid == "done" {
				return true, map[string]int64{}, nil
			}
			return false, map[string]int64{"instructions": 10, "skills": 4}, nil
		}}
	s := attachLine(t, "s1", "instructions", nil, "12345") +
		shapeLine(t, "s1", []map[string]any{{"type": "text", "text": "sys"}}, nil) +
		attachLine(t, "done", "instructions", nil, "zzzz") +
		line(t, assistant("s1", "u1", "m1", "r1", 5)) +
		attachLine(t, "s1", "instructions", nil, "AFTER-THE-FIRST-CALL") +
		attachLine(t, "s1", "hook_success", nil, "hh") +
		line(t, assistant("s1", "u2", "m2", "r2", 5))
	r, err := ParseClaude(strings.NewReader(s), 500, o)
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"s1//instructions": 15, "s1//skills": 4,
		"s1//system": jsonLen(t, []map[string]any{{"type": "text", "text": "sys"}}), "s1//tools": int64(len("null"))}, partsOf(r))
	assert.Equal(t, map[string]int{"s1": 1, "done": 1}, asked, "one lookup per lane")

	// A lane whose first record in the read is its API call needs no lookup.
	asked = map[string]int{}
	r, err = ParseClaude(strings.NewReader(line(t, assistant("s2", "u3", "m3", "r3", 5))+attachLine(t, "s2", "instructions", nil, "x")), 500, o)
	require.NoError(t, err)
	assert.Empty(t, r.ContextParts)
	assert.Empty(t, asked)

	// A failed lookup fails the parse: the file is retried next scan.
	o.LaneBaseline = func(string) (bool, map[string]int64, error) { return false, nil, errors.New("db busy") }
	_, err = ParseClaude(strings.NewReader(attachLine(t, "s1", "instructions", nil, "x")), 500, o)
	require.ErrorContains(t, err, "db busy")
}

func TestParseClaude_SkillListingRows(t *testing.T) {
	s := attachLine(t, "s1", "skill_listing", map[string]any{"names": []string{"review", "pdf", "brainstorming"}}, "0123456789", "0") +
		line(t, assistant("s1", "u1", "m1", "r1", 5)) +
		attachLine(t, "s1", "skill_listing", map[string]any{"names": []string{"late"}}, "1234")
	r := parse(t, s, ParseOptions{})
	got := map[string]int64{}
	for _, k := range r.SkillListing {
		assert.Equal(t, "s1", k.SessionUUID)
		got[k.Skill] = k.Bytes
	}
	assert.Equal(t, map[string]int64{"review": 3, "pdf": 3, "brainstorming": 3, "late": 4}, got)
}

func TestParseClaude_APIErrorStatus(t *testing.T) {
	s := line(t, map[string]any{"type": "assistant", "isApiErrorMessage": true, "apiErrorStatus": 429, "sessionId": "s1", "uuid": "e1",
		"timestamp": "2026-10-01T10:02:00Z", "message": map[string]any{"model": "<synthetic>", "content": []any{}}}) +
		line(t, map[string]any{"type": "assistant", "isApiErrorMessage": true, "sessionId": "s1", "uuid": "e2",
			"timestamp": "2026-10-01T10:02:01Z", "message": map[string]any{"model": "<synthetic>", "content": []any{}}})
	r := parse(t, s, ParseOptions{})
	require.Len(t, r.Events, 2)
	assert.Equal(t, "api_error", r.Events[0].Kind)
	assert.Equal(t, "429", r.Events[0].ErrorClass)
	assert.Empty(t, r.Events[1].ErrorClass)
}

// requestLine is an api-request record with the given context_management
// edits (nil = the request has no context_management).
func requestLine(t *testing.T, sid string, edits []map[string]any) string {
	t.Helper()
	params := map[string]any{"model": "claude-opus-5-5", "thinking": map[string]any{"type": "adaptive"}}
	if edits != nil {
		params["context_management"] = map[string]any{"edits": edits}
	}
	return line(t, map[string]any{"type": "api-request", "sessionId": sid, "querySource": "repl_main_thread", "params": params})
}

func metaLine(t *testing.T, sid, uuid string, content any) string {
	t.Helper()
	return line(t, map[string]any{"type": "user", "sessionId": sid, "uuid": uuid, "isMeta": true,
		"message": map[string]any{"role": "user", "content": content}})
}

func callsOf(r *ParseResult) []agentlogdb.AgentLogEvent {
	var out []agentlogdb.AgentLogEvent
	for _, e := range r.Events {
		if e.Kind == "api_call" {
			out = append(out, e)
		}
	}
	return out
}

// #3171: a call is marked ThinkingKept when the api-request before it keeps
// every thinking block (clear_thinking, keep "all"); a request keeping only
// some turns, one without context_management, and a call with no request
// record are not. A streaming copy of a call keeps the mark.
func TestParseClaude_ThinkingKeptFromRequest(t *testing.T) {
	keepAll := []map[string]any{{"type": "clear_thinking_20251015", "keep": "all"}}
	keepTwo := []map[string]any{{"type": "clear_thinking_20251015", "keep": map[string]any{"type": "thinking_turns", "value": 2}}}
	s := requestLine(t, "s1", keepAll) + line(t, assistant("s1", "u1", "m1", "r1", 5)) +
		line(t, assistant("s1", "u1b", "m1", "r1", 9)) + // a streaming copy, no request of its own
		requestLine(t, "s1", keepTwo) + line(t, assistant("s1", "u2", "m2", "r2", 5)) +
		requestLine(t, "s1", nil) + line(t, assistant("s1", "u3", "m3", "r3", 5)) +
		line(t, assistant("s1", "u4", "m4", "r4", 5)) + // no request record at all
		requestLine(t, "s1", keepAll) + line(t, assistant("s1", "u5", "m5", "r5", 5))
	calls := callsOf(parse(t, s, ParseOptions{}))
	require.Len(t, calls, 5)
	assert.Equal(t, []bool{true, false, false, false, true},
		[]bool{calls[0].ThinkingKept, calls[1].ThinkingKept, calls[2].ThinkingKept, calls[3].ThinkingKept, calls[4].ThinkingKept})
	assert.Equal(t, int64(9), calls[0].OutputTokens, "the larger streaming copy wins and keeps the mark")
}

// #3171: what enters a lane's context after its first call, besides tool
// results, is counted per class on the next call (bytes of the rendered
// text); before the first call it is the baseline (context parts), never an
// insert. A compact summary and the owner's own turn are not inserts; a
// streaming copy keeps the inserts of its call.
func TestParseClaude_InsertsBetweenCalls(t *testing.T) {
	s := attachLine(t, "s1", "instructions", nil, "0123456789") + // baseline
		line(t, assistant("s1", "u1", "m1", "r1", 5)) +
		attachLine(t, "s1", "agent_listing_delta", nil, "aaaa") +
		attachLine(t, "s1", "mcp_instructions_delta", nil, "mmm") +
		attachLine(t, "s1", "deferred_tools_record", nil) + // no rendered text: nothing entered
		attachLine(t, "s1", "nested_memory", nil, "nnnnn") +
		attachLine(t, "s1", "hook_success", nil, "hh") +
		attachLine(t, "s1", "queued_command", map[string]any{"commandMode": "task-notification"}, "qqqqqq") +
		attachLine(t, "s1", "queued_command", map[string]any{"commandMode": "prompt"}, "pp") +
		attachLine(t, "s1", "queued_command", map[string]any{"commandMode": "prompt", "origin": map[string]any{"kind": "peer"}}, "ppp") + // a peer message, not the owner
		attachLine(t, "s1", "queued_command", map[string]any{"commandMode": "prompt", "isMeta": true}, "pppp") +
		attachLine(t, "s1", "queued_command", map[string]any{"commandMode": "prompt", "origin": map[string]any{"kind": "human"}}, "o") +
		strings.Replace(attachLine(t, "s1", "queued_command", map[string]any{"commandMode": "prompt"}, "ppppp"), `{`, `{"isMeta":true,`, 1) + // a meta record
		attachLine(t, "s1", "edited_text_file", nil, "eeeeeee") +
		metaLine(t, "s1", "x1", "Another Claude session sent a message: hi") +
		metaLine(t, "s1", "x2", []map[string]any{{"type": "text", "text": "Base directory for this skill: /k"}}) +
		metaLine(t, "s1", "x3", "<system-reminder>r</system-reminder>") +
		line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "x4", "message": map[string]any{"role": "user",
			"content": "<task-notification>done</task-notification>"}}) +
		line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "x5", "message": map[string]any{"role": "user",
			"content": "Stop hook feedback: go on"}}) +
		line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "x6", "message": map[string]any{"role": "user",
			"content": "owner text"}}) +
		line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "x7", "isCompactSummary": true,
			"message": map[string]any{"role": "user", "content": "summary"}}) +
		line(t, assistant("s1", "u2", "m2", "r2", 5)) +
		line(t, assistant("s1", "u2b", "m2", "r2", 7)) + // streaming copy
		line(t, assistant("s1", "u3", "m3", "r3", 5))
	r := parse(t, s, ParseOptions{})
	calls := callsOf(r)
	require.Len(t, calls, 3)
	assert.Empty(t, calls[0].Inserts, "before the first call: baseline only")
	assert.Equal(t, int64(10), partsOf(r)["s1//instructions"])
	want := map[string]int64{
		"agents":        4,
		"mcp":           3,
		"instructions":  int64(5 + len("Base directory for this skill: /k")),
		"hooks":         int64(2 + len("Stop hook feedback: go on")),
		"notifications": int64(6 + 3 + 4 + 5 + len("Another Claude session sent a message: hi") + len("<task-notification>done</task-notification>")),
		"owner":         2 + 1,
		"other":         int64(7 + len("<system-reminder>r</system-reminder>")),
	}
	assert.Equal(t, want, agentlogdb.DecodeInserts(calls[1].Inserts))
	assert.Equal(t, int64(7), calls[1].OutputTokens, "the streaming copy replaced the call and kept its inserts")
	assert.Empty(t, calls[2].Inserts, "inserts are taken once")
	assert.Equal(t, int64(10), partsOf(r)["s1//instructions"], "nothing after the first call reaches the baseline")
}

// #3171: in a read that does not start at offset 0, a lane whose first call
// is already stored (or that has no LaneBaseline) counts what enters it as
// inserts of its next call, never as baseline.
func TestParseClaude_InsertsInIncrementalRead(t *testing.T) {
	s := attachLine(t, "s1", "agent_listing_delta", nil, "aaaa") + line(t, assistant("s1", "u2", "m2", "r2", 5))
	for name, o := range map[string]ParseOptions{
		"stored":          {LaneBaseline: func(string) (bool, map[string]int64, error) { return true, nil, nil }},
		"no LaneBaseline": {},
	} {
		o.Path, o.Folder = "/h/.claude/projects/-w/s1.jsonl", "/w"
		r, err := ParseClaude(strings.NewReader(s), 100, o)
		require.NoError(t, err, name)
		calls := callsOf(r)
		require.Len(t, calls, 1, name)
		assert.Equal(t, map[string]int64{"agents": 4}, agentlogdb.DecodeInserts(calls[0].Inserts), name)
		assert.Empty(t, r.ContextParts, name)
	}
}

// #3171: the carry seeds a read that resumes a file; a read from offset 0
// ignores it, and a carry that does not parse is counted, never fatal.
func TestParseClaude_Carry(t *testing.T) {
	stored := func(string) (bool, map[string]int64, error) { return true, nil, nil }
	o := ParseOptions{Path: "/h/.claude/projects/-w/s1.jsonl", Folder: "/w", LaneBaseline: stored}
	head := requestLine(t, "s1", []map[string]any{{"type": "clear_thinking_20251015", "keep": "all"}}) +
		attachLine(t, "s1", "agent_listing_delta", nil, "aaaa")
	r1, err := ParseClaude(strings.NewReader(head), 100, o)
	require.NoError(t, err)
	require.Empty(t, callsOf(r1))
	require.NotEmpty(t, r1.Carry)

	tail := line(t, assistant("s1", "u2", "m2", "r2", 5))
	o.Carry = r1.Carry
	r2, err := ParseClaude(strings.NewReader(tail), 100+int64(len(head)), o)
	require.NoError(t, err)
	calls := callsOf(r2)
	require.Len(t, calls, 1)
	assert.True(t, calls[0].ThinkingKept)
	assert.Equal(t, map[string]int64{"agents": 4}, agentlogdb.DecodeInserts(calls[0].Inserts))
	assert.JSONEq(t, `{"s1":{"last":"m2:r2"}}`, r2.Carry, "only the last call's key waits")

	r0, err := ParseClaude(strings.NewReader(line(t, assistant("s1", "u1", "m1", "r1", 5))), 0, o) // a reread from the start
	require.NoError(t, err)
	assert.False(t, callsOf(r0)[0].ThinkingKept)
	assert.Empty(t, callsOf(r0)[0].Inserts)

	o.Carry = "{bad"
	rb, err := ParseClaude(strings.NewReader(tail), 100, o)
	require.NoError(t, err)
	assert.Equal(t, 1, rb.Unknown["carry"])
	assert.Empty(t, callsOf(rb)[0].Inserts)
}

// #3171: an incremental read of a lane whose first call is not stored yet
// continues its baseline: what comes before that call (attachments and meta
// text alike) is baseline, never the call's inserts.
func TestParseClaude_IncrementalBaselineLaneStoresNoInserts(t *testing.T) {
	s := attachLine(t, "s1", "agent_listing_delta", nil, "aaaa") +
		metaLine(t, "s1", "x1", "Base directory for this skill: /k") +
		line(t, assistant("s1", "u1", "m1", "r1", 5))
	o := ParseOptions{Path: "/h/.claude/projects/-w/s1.jsonl", Folder: "/w",
		LaneBaseline: func(string) (bool, map[string]int64, error) { return false, map[string]int64{"instructions": 10}, nil }}
	r, err := ParseClaude(strings.NewReader(s), 100, o)
	require.NoError(t, err)
	calls := callsOf(r)
	require.Len(t, calls, 1)
	assert.Empty(t, calls[0].Inserts)
	assert.NotEmpty(t, r.ContextParts)
}

// #3171: a notification text that is not a meta record and that turnTrigger
// files as the owner's turn still counts as a notifications insert.
func TestParseClaude_OwnerTriggerNotificationIsInsert(t *testing.T) {
	text := "Another Claude session sent a message: hi"
	s := line(t, assistant("s1", "u1", "m1", "r1", 5)) +
		line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "x1", "message": map[string]any{"role": "user", "content": text}}) +
		line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "x2", "message": map[string]any{"role": "user", "content": "owner text"}}) +
		line(t, assistant("s1", "u2", "m2", "r2", 5))
	r := parse(t, s, ParseOptions{})
	calls := callsOf(r)
	require.Len(t, calls, 2)
	assert.Equal(t, map[string]int64{"notifications": int64(len(text))}, agentlogdb.DecodeInserts(calls[1].Inserts))
}

// A line another session delivered natively (a user record or a queued prompt
// with a peer origin, isMeta or not) is never the owner's turn or owner bytes:
// it counts as a notification (native session delivery, spec §8).
func TestAgentlogPeerPromptIsNotTheOwners(t *testing.T) {
	peer := map[string]any{"kind": "peer", "from": "unknown", "verifiedPeerPid": 4242}
	idle := "Another Claude session sent a message:\nnative line 1\n\nThis came from another Claude session — not typed by your user."
	s := line(t, assistant("s1", "u1", "m1", "r1", 5)) +
		line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "p1", "isMeta": true, "promptSource": "system", "origin": peer,
			"message": map[string]any{"role": "user", "content": idle}}) +
		line(t, map[string]any{"type": "user", "sessionId": "s1", "uuid": "p2", "origin": peer,
			"message": map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": "native 2"}}}}) +
		attachLine(t, "s1", "queued_command", map[string]any{"commandMode": "prompt", "origin": peer}, "native3") +
		line(t, assistant("s1", "u2", "m2", "r2", 5))
	r := parse(t, s, ParseOptions{})
	var turns []string
	for _, e := range r.Events {
		if e.Kind == "owner_turn" {
			turns = append(turns, e.Trigger)
		}
	}
	// The two peer user records wake the session like a notification; the
	// queued attachment is an insert only. None is the owner's.
	assert.Equal(t, []string{"notification", "notification"}, turns)
	calls := callsOf(r)
	require.Len(t, calls, 2)
	assert.Equal(t, map[string]int64{"notifications": int64(len(idle) + len("native 2") + len("native3"))},
		agentlogdb.DecodeInserts(calls[1].Inserts))
}
