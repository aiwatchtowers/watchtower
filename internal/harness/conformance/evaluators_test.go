package conformance

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/providers"
	"watchtower/internal/sessionfeed"
)

// The cell evaluators fail a module that gets the case wrong, not only one
// that lacks the facet: each test below breaks one behaviour of a working
// module and expects its cell to stop passing.

// misclassifier replays a recorded failure like the codex module but types
// every error as an overload.
type misclassifier struct {
	harness.Harness
	replay FailureReplayer
}

func (m misclassifier) ReplayFailure(b []byte) error { return m.replay.ReplayFailure(b) }
func (m misclassifier) ClassifyFailure(error) providers.Failure {
	return providers.Failure{Category: providers.Overload, Provider: string(m.ID())}
}

func TestConformance_FailureCellCatchesMisclassification(t *testing.T) {
	codex, err := harness.Lookup("codex")
	if err != nil {
		t.Fatal(err)
	}
	replay, ok := harness.As[FailureReplayer](codex)
	if !ok {
		t.Fatal("codex has no ReplayFailure")
	}
	cells := failureCells(misclassifier{codex, replay}, Fixtures{Dir: filepath.Join("..", "codex", "testdata", "conformance")})
	for _, c := range cells {
		if pass := c.status == statusPass; pass != (c.id == "failure/overload") {
			t.Errorf("%s: %s", c.id, c.status)
		}
	}
}

// claudeFeed is a feed reader over the claude module's recorded transcript.
func claudeFeed(t *testing.T) (feedReader, []byte, *sessionfeed.Feed) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "claude", "testdata", "conformance", "feed", "transcript.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	read := func(name string, body []byte, after *sessionfeed.Cursor) (*sessionfeed.Feed, error) {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, body, 0o644); err != nil {
			return nil, err
		}
		return sessionfeed.Build([]sessionfeed.Conversation{{AgentSessionID: "conformance", Path: path, Harness: "claude"}}, after, nil)
	}
	want, err := read("transcript.jsonl", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return read, raw, want
}

func TestConformance_TruncatedCellCatchesARereadFromTheStart(t *testing.T) {
	read, raw, want := claudeFeed(t)
	if c := truncatedCell(read, raw, want); c.status != statusPass {
		t.Fatalf("the working reader: %s", c.status)
	}
	ignoresCursor := func(name string, body []byte, _ *sessionfeed.Cursor) (*sessionfeed.Feed, error) {
		return read(name, body, nil)
	}
	if c := truncatedCell(ignoresCursor, raw, want); c.status == statusPass {
		t.Error("a reader that ignores the cursor passes the truncated cell")
	}
}

func TestConformance_UnknownRecordCellCatchesAReaderThatStops(t *testing.T) {
	read, raw, want := claudeFeed(t)
	if c := unknownRecordCell(read, raw, want); c.status != statusPass {
		t.Fatalf("the working reader: %s", c.status)
	}
	stops := func(name string, body []byte, after *sessionfeed.Cursor) (*sessionfeed.Feed, error) {
		if i := bytes.Index(body, []byte(unknownRecord)); i >= 0 {
			body = body[:i]
		}
		return read(name, body, after)
	}
	if c := unknownRecordCell(stops, raw, want); c.status == statusPass {
		t.Error("a reader that stops at an unknown record passes the unknown-record cell")
	}
}

// bucketsOf replays a fixed plan-usage answer.
type bucketsOf struct {
	fake
	buckets []harness.UsageBucket
}

func (b bucketsOf) ReplayPlanUsage([]byte) ([]harness.UsageBucket, error) { return b.buckets, nil }

func TestConformance_PlanUsageCellCatchesABucketWithNoLimit(t *testing.T) {
	fx := Fixtures{Dir: filepath.Join("..", "codex", "testdata", "conformance")}
	for name, buckets := range map[string][]harness.UsageBucket{
		"no bucket": nil,
		"no limit":  {{ID: "week", Used: 3}},
		"no id":     {{Used: 3, Limit: 10}},
		"negative":  {{ID: "week", Used: -1, Limit: 10}},
	} {
		cells, _ := planUsageCells(bucketsOf{buckets: buckets}, fx)
		if cells[0].status == statusPass {
			t.Errorf("%s: the plan-usage cell passes", name)
		}
	}
	cells, _ := planUsageCells(bucketsOf{buckets: []harness.UsageBucket{{ID: "week", Used: 3, Limit: 10}}}, fx)
	if cells[0].status != statusPass {
		t.Errorf("a good bucket: %s", cells[0].status)
	}
}

// puller is a module's analytics with one step replaced.
type puller struct {
	agentlog.AnalyticsPuller
	pick     func(agentlog.AnalyticsPuller, []db.AgentConversation, map[string]agentlogdb.AgentLogCursor) []agentlog.ImportCandidate
	change   func(*agentlog.ImportRequest)
	swallows bool
}

func (p puller) SessionsToImport(rows []db.AgentConversation, cursors map[string]agentlogdb.AgentLogCursor, now time.Time, live func(int64) bool) []agentlog.ImportCandidate {
	if p.pick != nil {
		return p.pick(p.AnalyticsPuller, rows, cursors)
	}
	return p.AnalyticsPuller.SessionsToImport(rows, cursors, now, live)
}

func (p puller) Import(ctx context.Context, r agentlog.ImportRequest) (*agentlog.ImportResult, error) {
	if p.change != nil {
		p.change(&r)
	}
	res, err := p.AnalyticsPuller.Import(ctx, r)
	if err != nil && p.swallows {
		return &agentlog.ImportResult{}, nil
	}
	return res, err
}

func TestConformance_AnalyticsCellsCatchABrokenImporter(t *testing.T) {
	h, err := harness.Lookup("opencode")
	if err != nil {
		t.Fatal(err)
	}
	module, ok := harness.As[agentlog.AnalyticsPuller](h)
	if !ok {
		t.Fatal("opencode has no importer")
	}
	fx := Fixtures{Dir: filepath.Join("..", "opencode", "testdata", "conformance")}
	for _, c := range []struct {
		name string
		p    puller
		fail string // the one cell that fails
	}{
		{"the working importer", puller{}, ""},
		{"picks what it read", puller{pick: func(p agentlog.AnalyticsPuller, rows []db.AgentConversation, _ map[string]agentlogdb.AgentLogCursor) []agentlog.ImportCandidate {
			return p.SessionsToImport(rows, nil, analyticsIdle, func(int64) bool { return true })
		}}, "analytics/sessions-to-import"},
		{"ignores the cursor", puller{change: func(r *agentlog.ImportRequest) { r.Cursors = nil }}, "analytics/import-again"},
		{"hides a failed export", puller{swallows: true}, "analytics/export-failure"},
	} {
		c.p.AnalyticsPuller = module
		cells, _ := pulledAnalyticsCells(h.ID(), c.p, fx, t.TempDir())
		if len(cells) != 4 {
			t.Fatalf("%s: %d cells", c.name, len(cells))
		}
		for _, got := range cells {
			if (got.status != statusPass) != (got.id == c.fail) {
				t.Errorf("%s: %s is %q", c.name, got.id, got.status)
			}
		}
	}
}

// badCoach is a Coach facet with one table entry broken per case.
type badCoach struct {
	files, folders []string
	dests          map[string]string
}

func (b badCoach) InstructionFiles() []string                { return b.files }
func (b badCoach) SkillFolders(func(string) string) []string { return b.folders }
func (b badCoach) CoachDestinations() map[string]string      { return b.dests }

func TestConformance_CoachCellsCatchABadTable(t *testing.T) {
	good := badCoach{files: []string{".github/x.md"}, folders: []string{".x/skills", "~/.x/skills"},
		dests: map[string]string{"skill_user": "skill_user:x", "skill_repo": "skill_repo:x", "instructions_repo": "instructions_repo:x"}}
	for _, c := range coachCells(good) {
		if c.status != statusPass {
			t.Fatalf("a good table fails %s: %s", c.id, c.status)
		}
	}
	cases := map[string]func(b *badCoach){
		"coach/instruction-files": func(b *badCoach) { b.files = []string{"../escape.md"} },
		"coach/skill-folders":     func(b *badCoach) { b.folders = []string{".x/skills", "~/../skills"} },
		"coach/destinations":      func(b *badCoach) { b.files = nil },
	}
	for id, breakIt := range cases {
		b := good
		breakIt(&b)
		for _, c := range coachCells(b) {
			if c.id == id && c.status == statusPass {
				t.Errorf("%s passes a broken table", id)
			}
		}
	}
	for name, dests := range map[string]map[string]string{
		"unknown destination": {"skill_maybe": "n"},
		"empty name":          {"skill_user": ""},
		"shared name":         {"skill_user": "n", "skill_repo": "n"},
	} {
		b := good
		b.dests = dests
		if s := destinationsStatus(b); s == statusPass {
			t.Errorf("%s passes", name)
		}
	}
	b := good
	b.folders = []string{"~/.x/skills"}
	if s := destinationsStatus(b); s == statusPass {
		t.Error("skill_repo without a folder skill folder passes")
	}
}
