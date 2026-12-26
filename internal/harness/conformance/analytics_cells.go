package conformance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
)

// analyticsSession is the session id the analytics cell reads its fixture
// as (a module reads a log only for a terminal session row's id).
const analyticsSession = "00000000-0000-4000-8000-000000000555"

// analyticsCells: cell analytics/import, for a module that imports its own
// session logs (agentlog.SessionLogs). The recorded log,
// analytics/events.jsonl, reads whole into rows (analytics/rows.golden.json
// pins them); cut in its last line (the host closed, or the read raced
// Copilot's write), the half line is not consumed, and a read on from
// where the cut read stopped yields exactly the rows the whole read did
// not: each line imported once. Read in slices of one row (MaxRows 1, the
// scan's batchRows cut small), each slice from the offset the last one
// consumed to and the working directory the last handed on, it yields the
// same rows, results and unknown counts as one read and ends at the same
// offset: a scan stopped between slices resumes
// without a gap or a duplicate.
func analyticsCells(d agentlog.SessionLogs, fx Fixtures) ([]cell, []golden) {
	c := cell{id: "analytics/import"}
	raw, missing := readFixture(fx, "analytics/events.jsonl")
	if missing != "" {
		c.status = missing
		return []cell{c}, nil
	}
	readMax := func(body []byte, start int64, maxRows int, cwd string) (*agentlog.ParseResult, error) {
		return d.ParseSessionLog(bytes.NewReader(body), start, agentlog.ParseOptions{Path: "events.jsonl", Folder: "/conformance",
			SessionUUID: analyticsSession, MaxRows: maxRows, SessionCWD: cwd})
	}
	read := func(body []byte, start int64) (*agentlog.ParseResult, error) { return readMax(body, start, 0, "") }
	whole, err := read(raw, 0)
	switch {
	case err != nil:
		c.status = "the recorded log fails to read: " + err.Error()
		return []cell{c}, nil
	case len(whole.Events) == 0:
		c.status = "the recorded log reads into no row"
		return []cell{c}, nil
	case whole.Consumed != int64(len(raw)):
		c.status = fmt.Sprintf("the read stops at byte %d of %d", whole.Consumed, len(raw))
		return []cell{c}, nil
	}
	gs := []golden{{path: filepath.Join(fx.Dir, "analytics", "rows.golden.json"), got: rowsJSON(whole, true)}}
	if msg := slicedMatches(raw, whole, readMax); msg != "" {
		c.status = msg
		return []cell{c}, gs
	}
	last := lastLine(raw)
	start := len(bytes.TrimRight(raw, "\n")) - len(last)
	first, err := read(append(append([]byte{}, raw[:start]...), last[:len(last)/2]...), 0)
	if err != nil {
		c.status = "the log fails to read with a cut last line: " + err.Error()
		return []cell{c}, gs
	}
	if first.Consumed != int64(start) {
		c.status = fmt.Sprintf("a cut last line is consumed to byte %d, want %d (the cut line's start)", first.Consumed, start)
		return []cell{c}, gs
	}
	rest, err := readMax(raw[start:], int64(start), 0, first.SessionCWD)
	switch {
	case err != nil:
		c.status = "reading on from the cut fails: " + err.Error()
	case !slices.Equal(keys(first.Events, rest.Events), keys(whole.Events)):
		c.status = "the rows read before the cut and on from it are not the whole log's, each once"
	default:
		c.status = statusPass
	}
	return []cell{c}, gs
}

// slicedMatches reads raw in slices of one row, each from the offset the
// last consumed to with the working directory the last handed on
// (ParseResult.SessionCWD, as the scan carries it), and reports how the
// slices differ from whole ("" when they do not).
func slicedMatches(raw []byte, whole *agentlog.ParseResult,
	readMax func([]byte, int64, int, string) (*agentlog.ParseResult, error)) string {
	all := &agentlog.ParseResult{Unknown: map[string]int{}}
	var start int64
	var cwd string
	for n := 0; ; n++ {
		if n > len(raw) {
			return "a read in slices of one row does not reach the log's end"
		}
		pr, err := readMax(raw[start:], start, 1, cwd)
		if err != nil {
			return "a read in slices of one row fails: " + err.Error()
		}
		all.Events = append(all.Events, pr.Events...)
		all.ToolResults = append(all.ToolResults, pr.ToolResults...)
		for k, v := range pr.Unknown {
			all.Unknown[k] += v
		}
		start, cwd = start+pr.Consumed, pr.SessionCWD
		if !pr.More {
			break
		}
	}
	switch {
	case start != whole.Consumed:
		return fmt.Sprintf("a read in slices of one row ends at byte %d, one read at %d", start, whole.Consumed)
	case !bytes.Equal(rowsJSON(all, false), rowsJSON(whole, false)):
		return "a read in slices of one row yields other rows than one read"
	}
	return ""
}

// keys are the row keys of the event lists, in order.
func keys(lists ...[]agentlogdb.AgentLogEvent) []string {
	var out []string
	for _, l := range lists {
		for _, e := range l {
			out = append(out, e.Key)
		}
	}
	return out
}

// goldenRow is a stored row as the golden pins it: what it says, without
// byte offsets and price versions (the key carries the offset), so a
// fixture holds no number a redaction check would read as live data.
type goldenRow struct {
	Key, Kind, TS                              string
	Name, Target, Trigger, Outcome, ErrorClass string `json:",omitempty"`
	InputTokens, OutputTokens, CacheReadTokens int64  `json:",omitempty"`
	CacheWrite5mTokens, CacheWrite1hTokens     int64  `json:",omitempty"`
	ThinkingTokens                             int64  `json:",omitempty"`
	CostEstimated                              bool   `json:",omitempty"`
}

// goldenResult is a tool result as the golden pins it.
type goldenResult struct {
	ToolUseID, TS, Outcome string
	ErrorClass             string `json:",omitempty"`
	HasResultBytes         bool   `json:",omitempty"`
	KeepDenied             bool   `json:",omitempty"`
}

// goldenSession is a read's session as the golden pins it: its reported
// AI units (nano-AIU, latest checkpoint).
type goldenSession struct {
	SessionUUID     string
	ReportedNanoAIU *int64 `json:",omitempty"`
}

// rowsJSON is the golden form of a read: its rows and tool results, and
// with sessions its sessions.
func rowsJSON(r *agentlog.ParseResult, sessions bool) []byte {
	rows := make([]goldenRow, 0, len(r.Events))
	for _, e := range r.Events {
		rows = append(rows, goldenRow{Key: e.Key, Kind: e.Kind, TS: e.TS, Name: e.Name, Target: e.Target, Trigger: e.Trigger,
			Outcome: e.Outcome, ErrorClass: e.ErrorClass, InputTokens: e.InputTokens, OutputTokens: e.OutputTokens,
			CacheReadTokens: e.CacheReadTokens, CacheWrite5mTokens: e.CacheWrite5mTokens, CacheWrite1hTokens: e.CacheWrite1hTokens,
			ThinkingTokens: e.ThinkingTokens, CostEstimated: e.CostEstimated})
	}
	results := make([]goldenResult, 0, len(r.ToolResults))
	for _, tr := range r.ToolResults {
		results = append(results, goldenResult{ToolUseID: tr.ToolUseID, TS: tr.TS, Outcome: tr.Outcome, ErrorClass: tr.ErrorClass,
			HasResultBytes: tr.ResultBytes != nil, KeepDenied: tr.KeepDenied})
	}
	var ss []goldenSession
	if sessions {
		for _, id := range slices.Sorted(maps.Keys(r.Sessions)) {
			ss = append(ss, goldenSession{SessionUUID: id, ReportedNanoAIU: r.Sessions[id].ReportedNanoAIU})
		}
	}
	raw, err := json.MarshalIndent(struct {
		Sessions    []goldenSession `json:",omitempty"`
		Events      []goldenRow
		ToolResults []goldenResult
		Unknown     map[string]int
	}{ss, rows, results, r.Unknown}, "", "  ")
	if err != nil {
		return []byte(err.Error())
	}
	return append(raw, '\n')
}
