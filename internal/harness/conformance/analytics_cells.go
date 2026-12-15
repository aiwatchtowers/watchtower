package conformance

import (
	"bytes"
	"encoding/json"
	"fmt"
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
// not: each line imported once.
func analyticsCells(d agentlog.SessionLogs, fx Fixtures) ([]cell, []golden) {
	c := cell{id: "analytics/import"}
	raw, missing := readFixture(fx, "analytics/events.jsonl")
	if missing != "" {
		c.status = missing
		return []cell{c}, nil
	}
	read := func(body []byte, start int64) (*agentlog.ParseResult, error) {
		return d.ParseSessionLog(bytes.NewReader(body), start, agentlog.ParseOptions{Path: "events.jsonl", Folder: "/conformance", SessionUUID: analyticsSession})
	}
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
	gs := []golden{{path: filepath.Join(fx.Dir, "analytics", "rows.golden.json"), got: rowsJSON(whole)}}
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
	rest, err := read(raw[start:], int64(start))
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
}

// rowsJSON is the golden form of a read: its rows and tool results.
func rowsJSON(r *agentlog.ParseResult) []byte {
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
			HasResultBytes: tr.ResultBytes != nil})
	}
	raw, err := json.MarshalIndent(struct {
		Events      []goldenRow
		ToolResults []goldenResult
		Unknown     map[string]int
	}{rows, results, r.Unknown}, "", "  ")
	if err != nil {
		return []byte(err.Error())
	}
	return append(raw, '\n')
}
