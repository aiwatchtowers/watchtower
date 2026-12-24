package cmd

import (
	"strings"
	"testing"
)

func TestZZ(t *testing.T) {
	e := newProofEnv(t, proofRun{provider: "claude", ticked: proofSources}, processedAnswers)
	seedTools(t, e)
	e.exec(t, `INSERT INTO targets (id, text, level, period_start, period_end, status, priority, ownership, source_type)
		VALUES (1, 'Agree the budget', 'day', '2026-01-02', '2026-01-02', 'todo', 'high', 'mine', 'manual'), (2, 'Cut the budget', 'week', '2026-01-02', '2026-01-09', 'todo', 'high', 'mine', 'manual')`)
	for _, c := range []string{"digest generate", "people generate", "memory consolidate", "day-plan generate --force", "targets suggest-links 1 --json",
		"targets generate --text budget --source-type track --source-id 1", "targets ai-update 1 --instruction shorten", "tracks create --text budget",
		"tracks watch 1 --text budget", "meeting-prep extract-topics --text budget", "tune digest.channel --instructions shorter", "ideas mine", "briefing generate", "catchup run"} {
		before := len(e.cloud.calls.cloudTags())
		code, out := e.cli(t, strings.Fields(c)...)
		t.Logf("%s: %d %.300q %v", c, code, out, e.cloud.calls.cloudTags()[before:])
	}
	t.Log(marksIn(joinStarts(e.cloud.starts(t))))
}

var processedAnswers = []answer{}
