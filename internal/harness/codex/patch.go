package codex

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"watchtower/internal/harness"
)

// patchTool is Codex's file tool: its hook input is {"command": "<patch>"}.
const patchTool = "apply_patch"

// patchPrograms are what a shell command writes files with in place of the
// tool: both names are on the PATH Codex gives its commands, and its own
// program takes the option as its first argument.
var patchPrograms = []string{patchTool, "applypatch", "--codex-run-as-apply-patch"}

// What an agent is told when Watchtower cannot tell which files a patch
// changes.
const (
	patchHint      = "the files of this patch are not clear: send one apply_patch with *** Begin Patch, one *** Add File, *** Update File or *** Delete File section for each file, and *** End Patch"
	patchManyHint  = "this patch changes too many files to check: split it into patches of at most 500 files each"
	patchShellHint = "to change files, use the apply_patch tool; if the call only mentions the name, run it as a plain rg, grep, git or go test command on its own"
)

// maxPatchFiles bounds the files of one patch: each is judged apart, within the
// guard hook's few seconds, and Codex runs a call whose hook did not answer.
const maxPatchFiles = 1000

// readPatchCall makes one Edit of an apply_patch call that names every file it
// changes, and adds its files to a shell command that Codex applies as a
// patch. Any other tool's call stays as it came.
func readPatchCall(ev *harness.Event) {
	switch ev.ToolName {
	case patchTool:
		patch := commandText(ev.ToolInput)
		original := ev.ToolInput
		ev.ToolName, ev.ToolInput = "", nil
		files, hint := patchFiles(patch, ev.Cwd)
		ev.UnreadTool, ev.UnreadHint = patchTool, hint
		if hint != "" {
			return
		}
		raw, err := json.Marshal(map[string]string{"file_path": files[0].Path, "patch": patch})
		if err != nil {
			ev.UnreadHint = patchHint
			return
		}
		ev.ToolName, ev.ToolInput, ev.RawInput = "Edit", raw, original
		ev.UnreadTool, ev.UnreadHint = "", ""
		ev.FlatTool, ev.Files = patchTool, files
	case "Bash":
		command := commandText(ev.ToolInput)
		files, hint := shellPatchFiles(command, ev.Cwd)
		if hint == "" {
			ev.FlatTool, ev.Files = patchTool, files
			return
		}
		if mayNamePatch(command) {
			ev.UnreadRuns, ev.UnreadHint = patchPrograms, hint
		}
	}
}

// mayNamePatch reports a text with the letters every one of patchPrograms has,
// in their order, whatever a shell drops between them (quotes, backslashes,
// empty expansions). Only such a command is read for a run of one.
func mayNamePatch(text string) bool {
	rest := "applypatch"
	for _, r := range strings.ToLower(text) {
		if rest != "" && r == rune(rest[0]) {
			rest = rest[1:]
		}
	}
	return rest == ""
}

// commandText is the input's command, "" when it has none.
func commandText(input json.RawMessage) string {
	var fields map[string]json.RawMessage // exact names, as Codex sends them
	var command string
	if json.Unmarshal(input, &fields) != nil || json.Unmarshal(fields["command"], &command) != nil {
		return ""
	}
	return command
}

// shellPatch is the one shell form Codex itself applies as a patch: the whole
// command is apply_patch with a heredoc, after a cd to a literal folder at
// most.
var shellPatch = regexp.MustCompile(`^\s*(?:cd[ \t]+(?:([\w./@+,:=][\w./@+,:=-]*)|"([^"$` + "`" + `\\\n~]+)"|'([^'\\\n~]+)')[ \t]+&&[ \t]*)?` +
	`(?:apply_patch|applypatch)[ \t]*<<[ \t]*(?:(\w+)|'(\w+)'|"(\w+)")[ \t]*\n`)

// shellNumber is an unquoted word Codex's shell grammar takes for a number.
var shellNumber = regexp.MustCompile(`^(?:0[xX][0-9a-fA-F]+|[0-9]+)$`)

// shellPatchFiles are the files of a command in that form. With an unquoted
// delimiter a text the shell could change is not read: what Codex sees and
// what a shell would pass on may then differ. hint is what to do instead, ""
// for a patch that was read.
func shellPatchFiles(command, cwd string) (files []harness.FileChange, hint string) {
	m := shellPatch.FindStringSubmatch(command)
	if m == nil {
		return nil, patchShellHint
	}
	folder, delimiter := m[1]+m[2]+m[3], m[4]+m[5]+m[6]
	body, after, found := strings.Cut("\n"+command[len(m[0]):]+"\n", "\n"+delimiter+"\n")
	if !found || strings.TrimSpace(after) != "" || m[4] != "" && strings.ContainsAny(body, "$`\\") {
		return nil, patchShellHint
	}
	if shellNumber.MatchString(m[1]) { // no folder's name to Codex: a shell runs it all
		return nil, patchShellHint
	}
	if folder != "" {
		if strings.HasPrefix(folder, "-") {
			return nil, patchShellHint
		}
		var ok bool
		if cwd, ok = patchPath(folder, cwd); !ok {
			return nil, patchShellHint
		}
	}
	files, hint = patchFiles(body, cwd)
	if hint == patchHint {
		hint = patchShellHint
	}
	return files, hint
}

// patchPath is a path of a patch as Codex resolves it: joined to the call's
// folder and cleaned, with no ~ and no file: address.
func patchPath(p, cwd string) (string, bool) {
	if p == "" || strings.ContainsFunc(p, unicode.IsControl) {
		return "", false
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p), true
	}
	if !filepath.IsAbs(cwd) {
		return "", false
	}
	return filepath.Join(cwd, p), true
}

// patchFiles are the files a patch changes, both names of a move (the old one
// is deleted). hint is what to do instead with a patch Codex refuses, one whose
// files are not certain and one of more than maxPatchFiles, "" otherwise.
func patchFiles(patch, cwd string) (files []harness.FileChange, hint string) {
	hunks, ok := parsePatch(patch)
	if !ok || len(hunks) == 0 {
		return nil, patchHint
	}
	at := map[string]int{} // where each file is in files
	add := func(p string, deleted bool) {
		if i, seen := at[p]; seen {
			files[i].Delete = files[i].Delete || deleted
			return
		}
		at[p] = len(files)
		files = append(files, harness.FileChange{Path: p, Delete: deleted})
	}
	changed := map[string]bool{}
	for _, h := range hunks {
		p, ok := patchPath(h.path, cwd)
		if !ok || changed[p] { // Codex refuses two changes of one file
			return nil, patchHint
		}
		changed[p] = true
		add(p, h.deletes || h.moved)
		if h.moved {
			to, ok := patchPath(h.moveTo, cwd)
			if !ok {
				return nil, patchHint
			}
			add(to, false)
		}
		if len(files) > maxPatchFiles {
			return nil, patchManyHint
		}
	}
	return files, ""
}

const (
	patchBegin       = "*** Begin Patch"
	patchEnd         = "*** End Patch"
	patchAdd         = "*** Add File: "
	patchDelete      = "*** Delete File: "
	patchUpdate      = "*** Update File: "
	patchMove        = "*** Move to: "
	patchEndOfFile   = "*** End of File"
	patchChunk       = "@@"
	patchChunkPrefix = "@@ "
)

// patchHunk is one file section of a patch.
type patchHunk struct {
	path    string
	deletes bool
	moved   bool
	moveTo  string
}

// patchLines are the lines of a patch without the heredoc Codex tolerates
// round it, or ok false when it has not both its ends.
func patchLines(patch string) (lines []string, ok bool) {
	lines = strings.Split(strings.TrimSpace(patch), "\n")
	for i := range lines {
		// Codex strips one \r as it splits and one as it reads a line.
		lines[i] = strings.TrimSuffix(strings.TrimSuffix(lines[i], "\r"), "\r")
	}
	whole := func(l []string) bool {
		return len(l) > 1 && strings.TrimSpace(l[0]) == patchBegin && strings.TrimSpace(l[len(l)-1]) == patchEnd
	}
	if whole(lines) {
		return lines, true
	}
	last := len(lines) - 1
	if last < 3 || !slices.Contains([]string{"<<EOF", "<<'EOF'", `<<"EOF"`}, lines[0]) || !strings.HasSuffix(lines[last], "EOF") {
		return nil, false
	}
	return lines[1:last], whole(lines[1:last])
}

// parsePatch reads a patch by the rules of Codex's own reader
// (codex-rs/apply-patch, streaming_parser.rs, 0.166.0). A header may be
// indented after another header or an added file, but not in an update, where
// an indented *** line is context. A patch Codex refuses is not ok, and
// neither is one for another environment: its files are on another machine.
func parsePatch(patch string) (hunks []patchHunk, ok bool) {
	lines, ok := patchLines(patch)
	if !ok {
		return nil, false
	}
	section := "" // the marker of the section the line is in
	var body updateBody
	for _, line := range lines[1 : len(lines)-1] {
		header := strings.TrimSpace(line)
		if section == patchEnd { // nothing but blank lines may follow the end
			if header != "" {
				return nil, false
			}
			continue
		}
		if section == patchUpdate {
			header = strings.TrimRightFunc(line, unicode.IsSpace)
		}
		marker, name := patchHeader(header)
		if marker == "" {
			switch section {
			case patchAdd:
				ok = strings.HasPrefix(line, "+")
			case patchUpdate:
				ok = body.take(line, header, &hunks[len(hunks)-1])
			default:
				ok = false
			}
			if !ok {
				return nil, false
			}
			continue
		}
		if section == patchUpdate && !body.complete() {
			return nil, false
		}
		section, body = marker, updateBody{}
		if marker == patchEnd {
			continue
		}
		hunks = append(hunks, patchHunk{path: name, deletes: marker == patchDelete})
	}
	return hunks, section != patchUpdate || body.complete()
}

func patchHeader(line string) (marker, name string) {
	if line == patchEnd {
		return patchEnd, ""
	}
	for _, m := range []string{patchAdd, patchDelete, patchUpdate} {
		if name, ok := strings.CutPrefix(line, m); ok {
			return m, name
		}
	}
	return "", ""
}

// updateBody is what the lines after an Update File header have come to.
type updateBody struct {
	chunks    int
	filled    bool // the last chunk has a line
	endOfFile bool // the last chunk ended with *** End of File
}

func (b *updateBody) complete() bool { return b.chunks > 0 && b.filled }

// take reads one line; trimmed is it without the blanks at its end. It is
// false for a line Codex refuses there.
func (b *updateBody) take(line, trimmed string, hunk *patchHunk) bool {
	chunk := trimmed == patchChunk || strings.HasPrefix(trimmed, patchChunkPrefix)
	if b.endOfFile {
		if trimmed == "" {
			return true
		}
		if !chunk {
			return false
		}
	}
	if b.chunks == 0 && !hunk.moved {
		if name, ok := strings.CutPrefix(trimmed, patchMove); ok {
			hunk.moved, hunk.moveTo = true, name
			return true
		}
	}
	switch {
	case chunk:
		if b.chunks > 0 && !b.filled {
			return false
		}
		b.chunks, b.filled, b.endOfFile = b.chunks+1, false, false
		return true
	case trimmed == patchEndOfFile:
		if b.chunks > 0 && !b.filled {
			return false
		}
		b.endOfFile = b.chunks > 0
		return true
	case line == "" || strings.ContainsAny(line[:1], " +-"):
		b.chunks, b.filled = max(b.chunks, 1), true
		return true
	}
	return false
}
