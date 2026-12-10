package sessionfeed

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	testTranscriptMax = 32 << 20 // of one transcript, its end
	testSubagentsMax  = 200      // a conversation's newest subagents
	testResultMax     = 64 << 10 // of one command's output, its end
)

// testRunRe matches a shell command that runs a test runner: the runner
// starts a command of its own, after assignments, time or timeout.
var testRunRe = regexp.MustCompile(`(?m)(?:^|[;&|({])\s*(?:(?:[A-Za-z_]\w*=(?:'[^']*'|"[^"]*"|\S*)|env|time|command|npx|timeout\s+\S+)\s+)*` +
	`(?:go\s+test|swift\s+test|cargo\s+(?:nextest|test)|(?:python3?\s+-m\s+)?pytest|python3?\s+-m\s+unittest|jest|vitest|` +
	`(?:npm|pnpm|yarn|bun)\s+(?:run\s+)?test[\w:-]*|make\s+(?:[^\s;&|]+\s+)*?[\w-]*test[\w-]*|xcodebuild\s[^\n;&|]*\btest|` +
	`(?:\./)?(?:gradlew|gradle|mvn)\s+[^\n;&|]*test|dotnet\s+test|rspec|phpunit)(?:\s|$|[;&|)])`)

type testResult struct {
	at   time.Time
	text string
}

// TestOutput is what the test runners the conversations ran printed, oldest
// first, the last limit bytes: each command with its output, the subagents'
// included. A command that sent its output elsewhere shows none of it.
func TestOutput(convs []Conversation, limit int) (string, error) {
	var all []testResult
	var errs []error
	read := func(path string, parse func([]byte) []testResult) {
		buf, err := readTail(path, testTranscriptMax)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
			return
		}
		all = append(all, parse(buf)...)
	}
	for _, c := range convs {
		if c.Codex {
			read(c.Path, codexTestResults)
			continue
		}
		read(c.Path, claudeTestResults)
		for _, f := range subagentTranscripts(strings.TrimSuffix(c.Path, ".jsonl")) {
			read(f, claudeTestResults)
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
	size, first := 0, len(all)
	for first > 0 && size+len(all[first-1].text) <= limit {
		first--
		size += len(all[first].text)
	}
	var b strings.Builder
	for _, r := range all[first:] {
		b.WriteString(r.text)
	}
	return b.String(), errors.Join(errs...)
}

// subagentTranscripts are the newest transcripts under
// <sessionDir>/subagents. Symlinks are never read.
func subagentTranscripts(sessionDir string) []string {
	dir := filepath.Join(sessionDir, "subagents")
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(dir, "agent-*.jsonl"))
	mod := map[string]time.Time{}
	var out []string
	for _, f := range files {
		if fi, err := os.Lstat(f); err == nil && fi.Mode().IsRegular() {
			mod[f] = fi.ModTime()
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return mod[out[i]].After(mod[out[j]]) })
	return out[:min(len(out), testSubagentsMax)]
}

func newTestResult(stamp, command, out string) testResult {
	at, _ := time.Parse(time.RFC3339Nano, stamp)
	if len(out) > testResultMax {
		out = string(dropPartialHead([]byte(out[len(out)-testResultMax:]), true))
	}
	return testResult{at: at, text: "$ " + clipSummary(firstLine(testRunRe.FindString(command))) + "\n" + strings.ToValidUTF8(strings.TrimSpace(out), "") + "\n\n"}
}

func claudeTestResults(buf []byte) []testResult {
	var out []testResult
	runs := map[string]string{}
	for _, line := range bytes.Split(buf, []byte{'\n'}) {
		var r record
		var blocks []block
		if len(line) == 0 || json.Unmarshal(line, &r) != nil || json.Unmarshal(r.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			switch {
			case r.Type == "assistant" && b.Type == "tool_use" && b.Name == "Bash":
				var in struct {
					Command string `json:"command"`
				}
				if json.Unmarshal(b.Input, &in) == nil && testRunRe.MatchString(in.Command) {
					runs[b.ID] = in.Command
				}
			case r.Type == "user" && b.Type == "tool_result" && runs[b.ToolUseID] != "":
				out = append(out, newTestResult(r.Timestamp, runs[b.ToolUseID], resultText(b.Content)))
				delete(runs, b.ToolUseID)
			}
		}
	}
	return out
}

func codexTestResults(buf []byte) []testResult {
	var out []testResult
	runs := map[string]string{}
	for _, line := range bytes.Split(buf, []byte{'\n'}) {
		var l codexLine
		if len(line) == 0 || json.Unmarshal(line, &l) != nil || l.Type != "response_item" {
			continue
		}
		var p struct {
			Type      string          `json:"type"`
			Arguments string          `json:"arguments"`
			Input     string          `json:"input"`
			CallID    string          `json:"call_id"`
			Output    json.RawMessage `json:"output"`
		}
		if json.Unmarshal(l.Payload, &p) != nil {
			continue
		}
		command := ""
		switch p.Type {
		case "function_call":
			command = codexCommand(p.Arguments)
		case "custom_tool_call":
			command = customCommand(p.Input)
		case "function_call_output", "custom_tool_call_output":
			if runs[p.CallID] != "" {
				text, _ := codexOutputText(p.Output)
				out = append(out, newTestResult(l.Timestamp, runs[p.CallID], text))
				delete(runs, p.CallID)
			}
		}
		if testRunRe.MatchString(command) {
			runs[p.CallID] = command
		}
	}
	return out
}
