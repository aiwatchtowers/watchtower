package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/shellread"
	"watchtower/internal/watchmanact"
)

// guardKey names one tool call for its pass (watchman_items.guard_key): a
// SHA-256 of the tool, the working directory and what the call does. For
// Bash that is the command alone, so another description or timeout is the
// same call; for any other tool the whole input as it came. It is made from
// the raw input: nothing else of the raw call is kept.
func guardKey(tool, cwd string, input json.RawMessage) string {
	what := string(input)
	if command, ok := bashCommand(tool, input); ok {
		what = command
	}
	// The lengths keep one part's end from reading as the next one's start.
	return guardHash(fmt.Sprintf("call\x00%d\x00%d\x00%s%s%s", len(tool), len(cwd), tool, cwd, what))
}

// mergeGuardKey names the one merge command the owner allowed. The command
// names its repository itself, so the key holds no folder.
func mergeGuardKey(command string) string { return watchmanact.MergePassKey(command) }

// mergeCheckKey names Watchman's check of the pull request pr: however the
// agent writes the merge, one check of it is open. It is never a pass's key.
func mergeCheckKey(pr *db.GuardPR) string {
	return guardHash(fmt.Sprintf("merge check\x00%s\x00%s\x00%d", pr.Host, strings.ToLower(pr.Repo), pr.Number))
}

// ownersPassKeys are the keys an owner's pass for the call may have: its own,
// and for a command the one of a merge he allowed.
func ownersPassKeys(tool, cwd string, input json.RawMessage) []string {
	keys := []string{guardKey(tool, cwd, input)}
	if command, ok := bashCommand(tool, input); ok {
		keys = append(keys, mergeGuardKey(command))
	}
	return keys
}

func guardHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// bashCommand is the command of a Bash call; false for another tool and for
// an input that holds none, which is then read whole.
func bashCommand(tool string, input json.RawMessage) (string, bool) {
	if tool != "Bash" {
		return "", false
	}
	var fields map[string]json.RawMessage // exact names, as permissionSummaryText reads them
	var command string
	if json.Unmarshal(input, &fields) != nil || json.Unmarshal(fields["command"], &command) != nil {
		return "", false
	}
	return command, command != ""
}

var shellAssignment = regexp.MustCompile(`^\w+=`)

// guardCallFolder is the folder a stopped call works in, for the branch its
// item names: the start folder dir, moved by a cd before the first git or gh
// command and by that git's -C. "" when the command names a folder only the
// shell knows.
func guardCallFolder(dir, command string) string {
	parts, ok := shellread.Split(command)
	if !ok {
		return dir
	}
	for _, p := range parts {
		w := p.Words
		for len(w) > 0 && shellAssignment.MatchString(w[0]) {
			w = w[1:]
		}
		switch {
		case len(w) == 2 && w[0] == "cd":
			dir = folderFrom(dir, w[1])
		case len(w) > 0 && w[0] == "cd": // home, or options
			dir = ""
		case len(w) > 0 && w[0] == "gh":
			return dir
		case len(w) > 0 && w[0] == "git":
			for i := 1; i+1 < len(w) && strings.HasPrefix(w[i], "-"); i++ {
				switch w[i] {
				case "-C":
					dir = folderFrom(dir, w[i+1])
					i++
				case "-c":
					i++
				}
			}
			return dir
		}
	}
	return dir
}

// folderFrom is path to as seen from dir, "" when it cannot be told.
func folderFrom(dir, to string) string {
	switch {
	case to == "" || strings.HasPrefix(to, "~") || strings.HasPrefix(to, "-") || strings.ContainsAny(to, "$`*?["):
		return ""
	case filepath.IsAbs(to):
		return filepath.Clean(to)
	case dir == "":
		return ""
	}
	return filepath.Join(dir, to)
}
