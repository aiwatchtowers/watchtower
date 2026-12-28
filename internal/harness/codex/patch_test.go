package codex

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
)

func wrapped(lines ...string) string {
	return "*** Begin Patch\n" + strings.Join(lines, "\n") + "\n*** End Patch"
}

func hookCall(t *testing.T, tool, command, cwd string) harness.Event {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": tool, "cwd": cwd,
		"tool_input": map[string]string{"command": command}})
	require.NoError(t, err)
	ev, err := adapter{}.Normalize(raw)
	require.NoError(t, err)
	return ev
}

func TestPatchFiles(t *testing.T) {
	kept := func(p string) harness.FileChange { return harness.FileChange{Path: p} }
	gone := func(p string) harness.FileChange { return harness.FileChange{Path: p, Delete: true} }
	for name, c := range map[string]struct {
		patch string
		want  []harness.FileChange
	}{
		"all kinds": {wrapped("*** Add File: a", "+x", "*** Update File: b", "@@ f", "-x", "+y", "*** Delete File: c"),
			[]harness.FileChange{kept("/w/a"), kept("/w/b"), gone("/w/c")}},
		"a move":              {wrapped("*** Update File: a", "*** Move to: d/b", "@@", "-x"), []harness.FileChange{gone("/w/a"), kept("/w/d/b")}},
		"an empty added file": {wrapped("*** Add File: a"), []harness.FileChange{kept("/w/a")}},
		"absolute and ..":     {wrapped("*** Delete File: /x/../y", "*** Add File: ../a"), []harness.FileChange{gone("/y"), kept("/a")}},
		"names as they are":   {wrapped("*** Add File: ~/a", "*** Add File: file:///b", "*** Add File: c d"), []harness.FileChange{kept("/w/~/a"), kept("/w/file:/b"), kept("/w/c d")}},
		"spaces around":       {" \n" + wrapped("  *** Add File: a  ") + "\n\n", []harness.FileChange{kept("/w/a")}},
		"carriage returns":    {strings.ReplaceAll(wrapped("*** Add File: a", "+x"), "\n", "\r\n"), []harness.FileChange{kept("/w/a")}},
		"a heredoc":           {"<<'EOF'\n" + wrapped("*** Add File: a") + "\nEOF", []harness.FileChange{kept("/w/a")}},
		"context with ***": {wrapped("*** Update File: a.md", " ***", " *** Add File: b", "+*** Delete File: c", "", "*** End of File"),
			[]harness.FileChange{kept("/w/a.md")}},
		"a header after an update": {wrapped("*** Update File: a", "+x", "*** Add File: b\t"), []harness.FileChange{kept("/w/a"), kept("/w/b")}},
		"a move onto another":      {wrapped("*** Update File: a", "*** Move to: b", "+x", "*** Delete File: b"), []harness.FileChange{gone("/w/a"), gone("/w/b")}},
	} {
		files, hint := patchFiles(c.patch, "/w")
		assert.Empty(t, hint, name)
		assert.Equal(t, c.want, files, name)
	}
}

func TestPatchFilesRefused(t *testing.T) {
	for name, patch := range map[string]string{
		"no text":               "",
		"no files":              "*** Begin Patch\n*** End Patch",
		"no begin":              "*** Add File: a\n*** End Patch",
		"no end":                "*** Begin Patch\n*** Add File: a",
		"text after the end":    wrapped("*** Add File: a", "*** End Patch", "*** Add File: b"),
		"an unknown header":     wrapped("*** Rename File: a"),
		"text before a file":    wrapped("x", "*** Add File: a"),
		"an environment":        wrapped("*** Environment ID: e", "*** Add File: a"),
		"a line that adds none": wrapped("*** Add File: a", "x"),
		"an empty update":       wrapped("*** Update File: a"),
		"a move with no change": wrapped("*** Update File: a", "*** Move to: b"),
		"an empty chunk":        wrapped("*** Update File: a", "@@", "*** Add File: b"),
		"a late move":           wrapped("*** Update File: a", "+x", "*** Move to: b"),
		"two moves":             wrapped("*** Update File: a", "*** Move to: b", "*** Move to: c", "+x"),
		"a move of no update":   wrapped("*** Add File: a", "*** Move to: b"),
		"no name":               wrapped("*** Add File: "),
		"one file twice":        wrapped("*** Add File: a", "*** Delete File: ./a"),
		"a NUL":                 wrapped("*** Add File: a\x00b"),
	} {
		_, hint := patchFiles(patch, "/w")
		assert.Equal(t, patchHint, hint, name)
	}
	_, hint := patchFiles(wrapped("*** Add File: /a", "*** Add File: b"), "")
	assert.Equal(t, patchHint, hint, "a relative name and no folder")
	files, hint := patchFiles(wrapped("*** Add File: /a"), "")
	assert.Empty(t, hint)
	assert.Equal(t, []harness.FileChange{{Path: "/a"}}, files)
}

func TestPatchFilesTooMany(t *testing.T) {
	var headers []string
	for i := range maxPatchFiles / 2 { // a move is two files
		headers = append(headers, fmt.Sprintf("*** Update File: a%d", i), fmt.Sprintf("*** Move to: b%d", i), "+x")
	}
	files, hint := patchFiles(wrapped(headers...), "/w")
	assert.Empty(t, hint)
	assert.Len(t, files, maxPatchFiles)

	patch := wrapped(append(headers, "*** Delete File: c")...)
	files, hint = patchFiles(patch, "/w")
	assert.Empty(t, files)
	assert.Equal(t, patchManyHint, hint)
	assert.Equal(t, patchManyHint, hookCall(t, "apply_patch", patch, "/w").UnreadHint)
	ev := hookCall(t, "Bash", "apply_patch <<'EOF'\n"+patch+"\nEOF\n", "/w")
	assert.Empty(t, ev.Files)
	assert.Equal(t, patchManyHint, ev.UnreadHint)
	assert.Equal(t, patchPrograms, ev.UnreadRuns)
}

func TestNormalizePatchCall(t *testing.T) {
	patch := wrapped("*** Add File: a", "+x", "*** Delete File: b")
	files := []harness.FileChange{{Path: "/w/a"}, {Path: "/w/b", Delete: true}}
	ev := hookCall(t, "apply_patch", patch, "/w")
	assert.Equal(t, "Edit", ev.ToolName)
	assert.Equal(t, "apply_patch", ev.FlatTool)
	assert.Equal(t, files, ev.Files)
	assert.Empty(t, ev.UnreadTool)
	want, err := json.Marshal(map[string]string{"command": patch})
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(ev.WholeInput()))
	want, err = json.Marshal(map[string]string{"file_path": "/w/a", "patch": patch})
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(ev.ToolInput))

	ev = hookCall(t, "apply_patch", "x", "/w")
	assert.Equal(t, []string{"", "apply_patch", patchHint}, []string{ev.ToolName, ev.UnreadTool, ev.UnreadHint})
	assert.Empty(t, ev.Files)

	// Codex names no other argument command: an exact name, no other case.
	raw, err := json.Marshal(map[string]any{"tool_name": "apply_patch", "cwd": "/w",
		"tool_input": map[string]string{"command": "x", "Command": patch}})
	require.NoError(t, err)
	ev, err = adapter{}.Normalize(raw)
	require.NoError(t, err)
	assert.Empty(t, ev.ToolName)

	for _, tool := range []string{"Edit", "mcp__acme__apply_patch", ""} {
		ev = hookCall(t, tool, patch, "/w")
		assert.Equal(t, tool, ev.ToolName)
		assert.Empty(t, ev.Files)
		assert.Empty(t, ev.UnreadRuns)
	}
}

func TestNormalizeShellPatch(t *testing.T) {
	patch := wrapped("*** Add File: a", "+x")
	doc := func(start string) string { return start + "\n" + patch + "\nEOF\n" }
	for command, want := range map[string]string{
		doc("apply_patch <<'EOF'"):                        "/w/a",
		doc("applypatch <<EOF"):                           "/w/a",
		doc(`apply_patch <<"EOF"`):                        "/w/a",
		doc("cd sub && apply_patch <<'EOF'"):              "/w/sub/a",
		doc("cd /x/y && apply_patch <<'EOF'"):             "/x/y/a",
		doc(`cd "a b" && apply_patch <<'EOF'`):            "/w/a b/a",
		doc("cd 'a b' && apply_patch <<'EOF'"):            "/w/a b/a",
		doc("cd '1' && apply_patch <<'EOF'"):              "/w/1/a",
		doc("cd 1a && apply_patch <<'EOF'"):               "/w/1a/a",
		"\n" + doc("cd .. && apply_patch << 'EOF'") + " ": "/a",
	} {
		ev := hookCall(t, "Bash", command, "/w")
		assert.Equal(t, "Bash", ev.ToolName, command)
		assert.Equal(t, []harness.FileChange{{Path: want}}, ev.Files, command)
		assert.Empty(t, ev.UnreadRuns, command)
	}
	for _, command := range []string{
		"grep apply_patch a", // the guard tells a mention from a run
		`"app"ly\_patc$@h p`,
		"APPLYPATCH p",
		"codex --codex-run-as-apply-patch p",
		doc("cd $X && apply_patch <<'EOF'"),
		doc(`cd "$X" && apply_patch <<'EOF'`),
		doc("cd ~/x && apply_patch <<'EOF'"),
		doc("cd - && apply_patch <<'EOF'"),
		doc("cd 1 && apply_patch <<'EOF'"),
		doc("cd 12 && apply_patch <<'EOF'"),
		doc("cd 0x1f && apply_patch <<'EOF'"),
		doc("cd sub; apply_patch <<'EOF'"),
		doc("cd sub || apply_patch <<'EOF'"),
		doc("apply_patch <<-'EOF'"),
		doc("apply_patch p <<'EOF'"),
		doc("apply_patch <<'EOF' | cat"),
		doc("apply_patch <<'EOF'") + "ls",
		"apply_patch <<'EOF'\n" + patch,
		"apply_patch <<EOF\n" + wrapped("*** Add File: $X") + "\nEOF",
		"apply_patch <<'EOF'\n" + wrapped("*** Rename File: a") + "\nEOF",
		"apply_patch '" + patch + "'",
	} {
		ev := hookCall(t, "Bash", command, "/w")
		assert.Equal(t, "Bash", ev.ToolName, command)
		assert.Empty(t, ev.Files, command)
		assert.Equal(t, patchPrograms, ev.UnreadRuns, command)
		assert.Equal(t, patchShellHint, ev.UnreadHint, command)
	}
	for _, command := range []string{"ls", "patch -p1 < a.diff"} {
		ev := hookCall(t, "Bash", command, "/w")
		assert.Empty(t, ev.Files, command)
		assert.Empty(t, ev.UnreadRuns, command)
		assert.Empty(t, ev.UnreadHint, command)
	}
}

// codexHunks is Codex's own reader ported state by state (parse_patch_text and
// StreamingPatchParser, codex-rs/apply-patch, 0.166.0): what it takes a patch
// to change, or ok false for one it refuses.
func codexHunks(patch string) (hunks []patchHunk, environment, ok bool) {
	lines := strings.Split(strings.TrimSpace(patch), "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	strict := func(l []string) bool {
		return len(l) > 0 && strings.TrimSpace(l[0]) == "*** Begin Patch" && strings.TrimSpace(l[len(l)-1]) == "*** End Patch"
	}
	if !strict(lines) {
		n := len(lines)
		if n < 4 || !slices.Contains([]string{"<<EOF", "<<'EOF'", "<<\"EOF\""}, lines[0]) || !strings.HasSuffix(lines[n-1], "EOF") || !strict(lines[1:n-1]) {
			return nil, false, false
		}
		lines = lines[1 : n-1]
	}
	type chunk struct {
		lines     int
		endOfFile bool
	}
	var chunks []chunk
	mode := "not started"
	notEmpty := func() bool { // ensure_update_hunk_is_not_empty
		return mode != "update" || len(chunks) > 0 && chunks[len(chunks)-1].lines > 0
	}
	header := func(line string) (taken, ok bool) { // handle_hunk_headers_and_end_patch
		if id, found := strings.CutPrefix(line, "*** Environment ID:"); mode == "started" && found {
			if environment || strings.TrimSpace(id) == "" {
				return false, false
			}
			environment = true
			return true, true
		}
		if line == "*** End Patch" {
			ok = notEmpty()
			mode = "ended"
			return true, ok
		}
		for _, h := range []struct{ marker, mode string }{{"*** Add File: ", "add"}, {"*** Delete File: ", "delete"}, {"*** Update File: ", "update"}} {
			if name, found := strings.CutPrefix(line, h.marker); found {
				ok = notEmpty()
				mode, chunks = h.mode, nil
				hunks = append(hunks, patchHunk{path: name, deletes: h.mode == "delete"})
				return true, ok
			}
		}
		return false, true
	}
	add := func() {
		if len(chunks) == 0 {
			chunks = append(chunks, chunk{})
		}
		chunks[len(chunks)-1].lines++
	}
	process := func(line string) bool {
		trimmed := strings.TrimSpace(line)
		switch mode {
		case "not started":
			mode = "started"
			return trimmed == "*** Begin Patch"
		case "ended":
			return trimmed == ""
		case "started", "add", "delete":
			taken, ok := header(trimmed)
			return ok && (taken || mode == "add" && strings.HasPrefix(line, "+"))
		}
		end := strings.TrimRight(line, " \t\r\n\v\f\u0085\u00a0\u2003")
		if taken, ok := header(end); taken || !ok {
			return ok
		}
		context := end == "@@" || strings.HasPrefix(end, "@@ ")
		last := chunk{lines: 1}
		if len(chunks) > 0 {
			last = chunks[len(chunks)-1]
		}
		hunk := &hunks[len(hunks)-1]
		if last.endOfFile {
			if end == "" {
				return true
			}
			if !context {
				return false
			}
		}
		if name, found := strings.CutPrefix(end, "*** Move to: "); found && len(chunks) == 0 && !hunk.moved {
			hunk.moved, hunk.moveTo = true, name
			return true
		}
		if context {
			chunks = append(chunks, chunk{})
			return last.lines > 0
		}
		if end == "*** End of File" {
			if len(chunks) > 0 {
				chunks[len(chunks)-1].endOfFile = true
			}
			return last.lines > 0
		}
		if line == "" || line[0] == ' ' || line[0] == '+' || line[0] == '-' {
			add()
			return true
		}
		return false
	}
	for i, line := range lines {
		if i == len(lines)-1 && strings.TrimSpace(line) == "*** End Patch" {
			return hunks, environment, notEmpty() && mode != "not started"
		}
		if i < len(lines)-1 {
			line = strings.TrimSuffix(line, "\r")
		}
		if !process(line) {
			return nil, environment, false
		}
	}
	return hunks, environment, false
}

// Whatever a patch looks like, this reader and Codex's own see the same files,
// so none that Codex would change is missed and no patch it takes is refused,
// but for one of another environment.
func TestPatchReaderAgreesWithCodex(t *testing.T) {
	parts := []string{"*** Begin Patch", "*** End Patch", "*** Add File: a", "*** Add File: b", "*** Delete File: c", "*** Update File: d",
		"*** Update File: e", "*** Move to: f", "*** End of File", "*** Environment ID: g", "*** Rename File: h", "***", "@@", "@@ x", "@@x", "+x", "-x", " x", "",
		"x", "*** Add File:", "+*** Add File: i", "<<'EOF'", "EOF"}
	around := []string{"", "", "", "", "", "", " ", "\t", "\r", "\r\r", "\u00a0", "\u2003"}
	check := func(patch string) (accepted bool) {
		want, environment, ok := codexHunks(patch)
		got, gotOK := parsePatch(patch)
		require.Equal(t, ok && !environment, gotOK, "%q", patch)
		if gotOK {
			require.Equal(t, want, got, "%q", patch)
		}
		return gotOK && len(got) > 1
	}
	r := rand.New(rand.NewSource(1)) // test data, the same in every run
	pick := func(from []string) string { return from[r.Intn(len(from))] }
	accepted := 0
	for range 100_000 {
		lines := make([]string, r.Intn(8))
		for i := range lines {
			lines[i] = pick(parts)
			if r.Intn(4) == 0 {
				lines[i] = pick(around) + lines[i] + pick(around)
			}
		}
		patch := strings.Join(lines, "\n")
		if r.Intn(10) > 0 {
			patch = pick(around) + "*** Begin Patch" + pick(around) + "\n" + patch + "\n" + pick(around) + "*** End Patch" + pick(around)
		}
		if check(patch) {
			accepted++
		}
	}
	assert.Greater(t, accepted, 200, "too few patches with files were made")
}

func TestPatchPath(t *testing.T) {
	for _, c := range []struct{ path, cwd, want string }{
		{"a", "/w", "/w/a"}, {"./a//b/", "/w", "/w/a/b"}, {"../../../a", "/w", "/a"}, {"/a/..//b", "", "/b"}, {"%2e%2e/a", "/w", "/w/%2e%2e/a"},
		{"a", "", ""}, {"a", "w", ""}, {"", "/w", ""},
	} {
		got, ok := patchPath(c.path, c.cwd)
		assert.Equal(t, c.want != "", ok, "%q", c.path)
		assert.Equal(t, filepath.FromSlash(c.want), got, "%q", c.path)
	}
}
