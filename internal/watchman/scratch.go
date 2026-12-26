package watchman

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"watchtower/internal/shellread"
)

// UserPlaces are PermissionAsk's UID and TempDir of the running process.
// The temporary folder is "" when it cannot be resolved, or when it is the
// root, the home folder or a folder above it.
func UserPlaces() (uid int, tempDir string) {
	uid = os.Getuid()
	temp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil || !filepath.IsAbs(temp) || temp == "/" {
		return uid, ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return uid, ""
	}
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	if home == temp || strings.HasPrefix(home, temp+"/") {
		return uid, ""
	}
	return uid, temp
}

// resolvePath is absolute path p with its symbolic links resolved; what
// does not exist yet is kept as named. ok is false for a relative path, one
// with a .. (it would leave a link's target, not its place) or one that
// cannot be resolved (a dangling link, a folder that cannot be read).
func resolvePath(p string) (resolved string, ok bool) {
	if !path.IsAbs(p) || slices.Contains(strings.Split(p, "/"), "..") {
		return "", false
	}
	cur, rest := path.Clean(p), ""
	for {
		_, err := os.Lstat(cur)
		switch {
		case err == nil:
			target, err := filepath.EvalSymlinks(cur)
			return path.Join(target, rest), err == nil
		case !errors.Is(err, fs.ErrNotExist) || cur == "/":
			return "", false
		}
		cur, rest = path.Dir(cur), path.Join(path.Base(cur), rest)
	}
}

// inScratch reports a path strictly below a folder named scratchpad inside
// the user's /tmp/claude-<uid>, after its links are resolved.
func inScratch(r PermissionAsk, p string) bool {
	if r.UID <= 0 {
		return false
	}
	roots := []string{fmt.Sprintf("/private/tmp/claude-%d", r.UID), fmt.Sprintf("/tmp/claude-%d", r.UID)}
	p, ok := resolveBelow(p, roots)
	if !ok {
		return false
	}
	for _, root := range roots {
		if rest, ok := strings.CutPrefix(p, root+"/"); ok {
			parts := strings.Split(rest, "/")
			i := slices.Index(parts, "scratchpad")
			return i >= 0 && i < len(parts)-1
		}
	}
	return false
}

// inSharedTemp reports a path below /tmp, /private/tmp or the user's
// temporary folder, after its links are resolved.
func inSharedTemp(r PermissionAsk, p string) bool {
	roots := []string{"/private/tmp", "/tmp"}
	if r.TempDir != "" {
		roots = append(roots, r.TempDir)
	}
	_, ok := resolveBelow(p, roots)
	return ok
}

// resolveBelow is resolvePath for a path below one of roots, as written and
// once resolved. A path elsewhere is not looked up at all: it may be on a
// slow volume. macOS names /private/var and /private/tmp without /private
// too.
func resolveBelow(p string, roots []string) (resolved string, ok bool) {
	below := func(p string, short bool) bool {
		return slices.ContainsFunc(roots, func(root string) bool {
			return strings.HasPrefix(p, root+"/") || short && strings.HasPrefix("/private"+p, root+"/")
		})
	}
	if !below(p, true) {
		return "", false
	}
	resolved, ok = resolvePath(p)
	return resolved, ok && below(resolved, false)
}

// scratchOperand reports an rm operand in scratch. A shell expands it
// first, so expansions and braces are out, and a glob may stand in the last
// name only (rm removes a link it matches there, not the link's target).
func scratchOperand(r PermissionAsk, p string) bool {
	return !strings.ContainsAny(p, "$`~{}()<>|^#\\\"'") && !strings.ContainsAny(path.Dir(p), "*?[]") && inScratch(r, p)
}

// linksUnchangedBeforeRm reports a call that makes no link before its last
// rm: links are resolved before the call runs, so a part that could change
// one (ln, a script, a nested shell) would move a delete out of scratch.
// Every rm must be a part of its own, written directly.
func linksUnchangedBeforeRm(summary string) bool {
	direct, plain := 0, true
	for _, p := range shellread.SplitCommands(withoutFileText(summary)) {
		if strings.TrimSpace(p.Text) == "" {
			continue
		}
		words, ok := plainWords(p.Text)
		if ok && words[0] == "rm" {
			if !plain {
				return false
			}
			direct++
			continue
		}
		plain = plain && ok && literalText(p.Text) && (plainReader(words) || writesHeredocToFile(p.Text))
	}
	for _, c := range commands(summary) {
		if c.w[0] == "rm" {
			direct--
		}
	}
	return direct == 0
}
