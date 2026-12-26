package watchmanblock

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// writeTools are the file tools that change a file.
var writeTools = map[string]bool{"Write": true, "Edit": true, "MultiEdit": true, "NotebookEdit": true}

// pathFields are the fields of a file tool that name its file.
var pathFields = []string{"file_path", "notebook_path", "path"}

// maxShown is how many characters of a tool's input the owner is shown.
const maxShown = 4000

// toolCall is a stopped call of a tool other than Bash: summary as the guard
// judged it, shown as the owner sees it.
type toolCall struct{ tool, summary, cwd, shown string }

// readTool reads the stored text of such a call, as the guard hook wrote it.
// ok is false for any other text, a shell command among them.
func readTool(text string) (call toolCall, ok bool) {
	c, err := watchman.ReadGuardCheckedCall(text)
	if err != nil || c.Tool == "" || c.Tool == "Bash" {
		return call, false
	}
	call = toolCall{tool: c.Tool, cwd: c.Cwd}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(c.Call), &fields) != nil {
		call.summary, call.shown = c.Call, clip(toolName(c.Tool)+"\n"+c.Call)
		return call, true
	}
	// A file tool's relative path counts from the call's folder (watchmanGuardSummary of
	// cmd/workbench_watchman_guard.go).
	for _, key := range pathFields {
		p := field(fields, key)
		if strings.HasPrefix(c.Tool, "mcp__") || p == "" || filepath.IsAbs(p) || strings.HasPrefix(p, "~") || !filepath.IsAbs(c.Cwd) {
			continue
		}
		if raw, err := json.Marshal(filepath.Join(c.Cwd, p)); err == nil {
			fields[key] = raw
		}
	}
	switch c.Tool {
	case "Edit", "Write", "NotebookEdit":
		call.summary = cmp.Or(field(fields, "file_path"), field(fields, "notebook_path"))
	}
	if call.summary == "" {
		raw, err := json.Marshal(fields)
		if err != nil {
			return call, false
		}
		call.summary = string(raw)
	}
	call.shown = clip(toolText(c.Tool, fields))
	return call, true
}

// toolName is a tool's own name, without its server's.
func toolName(tool string) string {
	if i := strings.LastIndex(tool, "__"); i >= 0 {
		return tool[i+2:]
	}
	return tool
}

// field is a text field of a tool's input, "" for any other value.
func field(fields map[string]json.RawMessage, key string) string {
	var v string
	if json.Unmarshal(fields[key], &v) != nil {
		return ""
	}
	return v
}

// toolText is a tool's call in lines: its name, then each field, its file
// first.
func toolText(tool string, fields map[string]json.RawMessage) string {
	keys := slices.Sorted(maps.Keys(fields))
	slices.SortStableFunc(keys, func(a, b string) int {
		return cmp.Compare(rank(a), rank(b))
	})
	lines := []string{toolName(tool)}
	for _, key := range keys {
		var v string
		if json.Unmarshal(fields[key], &v) != nil {
			var raw bytes.Buffer
			if json.Compact(&raw, fields[key]) != nil {
				continue // Unmarshal took it, so it is valid
			}
			v = raw.String()
		}
		sep := ": "
		if strings.Contains(v, "\n") {
			sep = ":\n"
		}
		lines = append(lines, key+sep+v)
	}
	return strings.Join(lines, "\n")
}

func rank(key string) int {
	if slices.Contains(pathFields, key) {
		return 0
	}
	return 1
}

// clip cuts a long text and says so.
func clip(s string) string {
	n := utf8.RuneCountInString(s)
	if n <= maxShown {
		return s
	}
	return string([]rune(s)[:maxShown]) + fmt.Sprintf("\n%d more characters are not shown", n-maxShown)
}

// ToolPR is the pull request a merging tool's input names, nil when it names
// none.
func ToolPR(input string) *db.GuardPR {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(input), &fields) != nil {
		return nil
	}
	pr := db.GuardPR{Repo: field(fields, "repo")}
	if owner := field(fields, "owner"); owner != "" && pr.Repo != "" {
		pr.Repo = owner + "/" + pr.Repo
	}
	for _, key := range []string{"pullNumber", "pull_number", "pull_request_number", "prNumber", "pr_number", "number", "merge_request_iid"} {
		if json.Unmarshal(fields[key], &pr.Number) == nil && pr.Number > 0 {
			return &pr
		}
	}
	return nil
}
