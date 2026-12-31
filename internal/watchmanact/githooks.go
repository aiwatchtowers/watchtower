package watchmanact

import (
	"bytes"
	"context"
	"crypto/sha1" // #nosec G505 -- a file name for a path, not a security use
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"

	"watchtower/internal/fsutil"
	"watchtower/internal/logredact"
)

// Git at the ref (spec 2026-11-16-watchman-design §5 item 1, D30): an armed
// session's worktree gets core.hooksPath — at the worktree level only — set
// to HooksDir, a directory holding a script for every client-side hook
// name. pre-push refuses, while the worktree is armed, a push to
// main/master, a tag push, a deletion and a non-fast-forward push, unless the
// owner allowed exactly that push (it asks HookCLI); then,
// armed or not, every script runs the worktree's previous hook of its name,
// so the repository's own hooks keep working. Unarmed is pass-through, so
// the hooks may stay until the worktree goes.
//
// Accepted gaps of this layer (the guard hook and the feature note cover
// them): `git push --no-verify`, a hooks path given on the command line
// (`-c core.hooksPath=…`, GIT_CONFIG_COUNT), `git send-pack`, and pushing
// the branch from the main checkout or another unarmed worktree of the same
// repository. A disarm racing the daemon's upkeep can leave the hooks set on
// a worktree no longer armed: they pass through, so nothing is refused.

// ClientHookNames are the client-side hook names of githooks(5) — every
// hook git runs in a working repository; the server-side ones (pre-receive,
// update, proc-receive, post-receive, post-update, receive-report) are left
// out. With no previous hook, a pass-through receive-report would even break
// pushes: its empty stdout replaces the status report sent to the client.
// Pinned against the installed git's `git help hooks` by
// TestClientHookNames_CoverInstalledGit.
var ClientHookNames = []string{
	"applypatch-msg", "pre-applypatch", "post-applypatch",
	"pre-commit", "pre-merge-commit", "prepare-commit-msg", "commit-msg", "post-commit",
	"pre-rebase", "post-checkout", "post-merge", "pre-push", "pre-auto-gc", "post-rewrite",
	"sendemail-validate", "post-index-change", "reference-transaction", "push-to-checkout",
	"fsmonitor-watchman",
	"p4-changelist", "p4-prepare-changelist", "p4-post-changelist", "p4-pre-submit",
}

// HooksDir is <workspace>/watchman/hooks, the hooks path of armed worktrees.
func HooksDir(workspace string) string { return filepath.Join(workspace, "watchman", "hooks") }

// hooksPrevDir holds one record per worktree: its previous hooks.
func hooksPrevDir(workspace string) string { return filepath.Join(workspace, "watchman", "hooks-prev") }

// hooksRecord is a worktree's state before Watchman set its hooks path:
// its resolved top level and git dir (the scripts find their record by the
// git dir), the hooks directory its own worktree-level config named
// ("" = none: the scripts read the other config levels when they run, so a
// later retarget of the shared or global hooks path keeps chaining), and
// the direct worktree-level core.hooksPath (nil = unset; what RestoreHooks
// puts back). On disk, `worktree `, `gitdir `, optional `hooks ` and
// optional `value ` lines.
type hooksRecord struct {
	Worktree, GitDir, Hooks string
	Value                   *string
}

func recordPath(workspace, top string) string {
	sum := sha1.Sum([]byte(top)) // #nosec G401 -- a file name, not a security use
	return filepath.Join(hooksPrevDir(workspace), hex.EncodeToString(sum[:]))
}

func (r hooksRecord) encode() ([]byte, error) {
	lines := [][2]string{{"worktree", r.Worktree}, {"gitdir", r.GitDir}}
	if r.Hooks != "" {
		lines = append(lines, [2]string{"hooks", r.Hooks})
	}
	if r.Value != nil {
		lines = append(lines, [2]string{"value", *r.Value})
	}
	var b bytes.Buffer
	for _, l := range lines {
		if strings.ContainsAny(l[1], "\r\n") {
			return nil, gitErrorf("the %s path has a line break: %s", l[0], logredact.Text(strconv.Quote(l[1])))
		}
		fmt.Fprintf(&b, "%s %s\n", l[0], l[1])
	}
	return b.Bytes(), nil
}

// readRecord reads a record; a missing file, or one without its worktree
// and gitdir lines, is an error.
func readRecord(path string) (hooksRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return hooksRecord{}, err
	}
	var r hooksRecord
	for _, line := range strings.Split(string(raw), "\n") {
		key, value, _ := strings.Cut(line, " ")
		switch key {
		case "worktree":
			r.Worktree = value
		case "gitdir":
			r.GitDir = value
		case "hooks":
			r.Hooks = value
		case "value":
			r.Value = &value
		}
	}
	if r.Worktree == "" || r.GitDir == "" {
		return hooksRecord{}, gitErrorf("%s is not a hooks record", logredact.Text(path))
	}
	return r, nil
}

// lockHooks serialises EnsureHooks and RestoreHooks across processes (the
// `watchman arm|disarm` CLI and the daemon's upkeep).
func lockHooks(ctx context.Context, workspace string) (_ func(), err error) {
	dir := filepath.Join(workspace, "watchman")
	path := filepath.Join(dir, "hooks.lock")
	defer func() { err = hidePaths(err, path) }()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, gitErrorf("creating %s: %w", logredact.Text(dir), err)
	}
	unlock, err := fsutil.LockFile(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("locking the watchman hooks: %w", err)
	}
	return unlock, nil
}

// GuardUnsupportedError means the repository's shared config holds core.worktree
// or core.bare = true, which extensions.worktreeConfig would make wrong for
// its other worktrees, so Watchman installs no git guard there.
type GuardUnsupportedError struct{ Repo string }

func (e *GuardUnsupportedError) Error() string {
	return "Watchman's git guard cannot be installed in " + e.Repo + ": shared core.worktree/core.bare — the other layers still apply"
}

// CheckGuardLayout reads, without writing, whether the git guard can be
// installed in folder's repository: a *GuardUnsupportedError when the
// shared config has core.worktree or core.bare = true.
func CheckGuardLayout(ctx context.Context, folder string) error {
	top, err := WorktreeRoot(ctx, folder)
	if err != nil {
		return err
	}
	return checkLayout(ctx, top)
}

func checkLayout(ctx context.Context, top string) error {
	_, worktreeSet, err := gitConfigGet(ctx, top, "--local", "core.worktree")
	if err != nil {
		return err
	}
	bare, _, err := gitConfigGet(ctx, top, "--local", "--type=bool", "core.bare")
	if err != nil {
		return err
	}
	if !worktreeSet && bare != "true" {
		return nil
	}
	common, err := runGit(ctx, top, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return fmt.Errorf("reading the git common dir: %w", err)
	}
	repo := filepath.Clean(strings.TrimSpace(string(common)))
	if filepath.Base(repo) == ".git" {
		repo = filepath.Dir(repo)
	}
	return &GuardUnsupportedError{Repo: repo}
}

// EnsureHooks makes the worktree run Watchman's hooks. It refuses a
// repository whose shared layout the worktree config would break
// (*GuardUnsupportedError), (re)writes the hook scripts whose content
// differs, enables extensions.worktreeConfig, and — unless the worktree's
// own core.hooksPath is HooksDir already — records the worktree's previous
// hooks and sets core.hooksPath with `git config --worktree` (never the
// shared config). Calling it again changes nothing. An owner's later
// change of the worktree value while armed is taken as the new previous
// value and the hooks path is set again (the layer holds while armed);
// RestoreHooks gives the owner's value back at disarm.
func EnsureHooks(ctx context.Context, worktree, workspace string) (err error) {
	defer func() { err = hidePaths(err) }()
	unlock, err := lockHooks(ctx, workspace)
	if err != nil {
		return err
	}
	defer unlock()
	top, err := WorktreeRoot(ctx, worktree)
	if err != nil {
		return err
	}
	if err := checkLayout(ctx, top); err != nil {
		return err
	}
	if err := writeHookScripts(workspace); err != nil {
		return err
	}
	if err := enableWorktreeConfig(ctx, top); err != nil {
		return err
	}
	gitDir, err := absGitDir(ctx, top)
	if err != nil {
		return err
	}
	own := HooksDir(workspace)
	cur, set, err := gitConfigGet(ctx, top, "--worktree", "core.hooksPath")
	if err != nil {
		return err
	}
	rec := recordPath(workspace, top)
	if set && filepath.Clean(cur) == own {
		if _, err := readRecord(rec); err == nil {
			return nil
		}
		// The record went missing: the scripts fall back to the other
		// config levels, as for a worktree that had no value of its own.
		return writeRecord(rec, hooksRecord{Worktree: top, GitDir: gitDir})
	}
	r := hooksRecord{Worktree: top, GitDir: gitDir}
	if set {
		v := cur
		r.Value = &v
	}
	// The worktree level's effective value, includes followed.
	eff, effSet, err := gitConfigGet(ctx, top, "--worktree", "--includes", "--type=path", "core.hooksPath")
	if err != nil {
		return err
	}
	if abs := absHooks(top, eff); effSet && abs != own {
		r.Hooks = abs
	}
	if err := writeRecord(rec, r); err != nil {
		return err
	}
	if _, err := runGit(ctx, top, "config", "--worktree", "core.hooksPath", own); err != nil {
		return fmt.Errorf("setting the worktree's core.hooksPath: %w", err)
	}
	return nil
}

// ErrHooksRecordUnreadable means RestoreHooks found Watchman's hooks path but
// not the record of what was there before, so it left the hooks in place
// (they pass through while the worktree is not armed).
var ErrHooksRecordUnreadable = errors.New("the record of the worktree's previous hooks cannot be read; the Watchman hooks stay (they pass through while not armed)")

// RestoreHooks puts back the worktree's previous core.hooksPath (or unsets
// it) only while the worktree's value is still HooksDir, so an owner's later
// change is never overwritten, and drops the record. A record that cannot
// be read leaves the hooks and returns ErrHooksRecordUnreadable for the
// caller to log.
func RestoreHooks(ctx context.Context, worktree, workspace string) error {
	unlock, err := lockHooks(ctx, workspace)
	if err != nil {
		return err
	}
	defer unlock()
	return restoreHooksLocked(ctx, worktree, workspace)
}

// restoreHooksLocked is RestoreHooks for a caller holding lockHooks.
func restoreHooksLocked(ctx context.Context, worktree, workspace string) (err error) {
	defer func() { err = hidePaths(err) }()
	top, err := WorktreeRoot(ctx, worktree)
	if err != nil {
		return err
	}
	rec := recordPath(workspace, top)
	// Without the extension `--worktree` would reach the shared config,
	// and Watchman never set anything there.
	on, _, err := gitConfigGet(ctx, top, "--type=bool", "extensions.worktreeConfig")
	if err != nil {
		return err
	}
	if on != "true" {
		return removeRecord(rec)
	}
	cur, set, err := gitConfigGet(ctx, top, "--worktree", "core.hooksPath")
	if err != nil {
		return err
	}
	if !set || filepath.Clean(cur) != HooksDir(workspace) {
		return removeRecord(rec)
	}
	r, err := readRecord(rec)
	if err != nil {
		return gitErrorf("%s: %w (%v)", logredact.Text(top), ErrHooksRecordUnreadable, logredact.Text(logredact.Full(err)))
	}
	if r.Value != nil {
		_, err = runGit(ctx, top, "config", "--worktree", "core.hooksPath", *r.Value)
	} else {
		_, err = runGit(ctx, top, "config", "--worktree", "--unset", "core.hooksPath")
	}
	if err != nil {
		return fmt.Errorf("restoring the worktree's core.hooksPath: %w", err)
	}
	return removeRecord(rec)
}

func writeRecord(path string, r hooksRecord) error {
	data, err := r.encode()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return gitErrorf("creating %s: %w", logredact.Text(filepath.Dir(path)), err)
	}
	if err := fsutil.WriteFileAtomic(path, data, 0o644); err != nil {
		return fmt.Errorf("writing the hooks record: %w", err)
	}
	return nil
}

func removeRecord(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("removing the hooks record: %w", err)
	}
	return nil
}

// WorktreeRoot is the canonical top level of the git worktree holding
// folder (symlinks resolved): the key the hooks are installed and restored
// under, so two paths to one worktree are one worktree.
func WorktreeRoot(ctx context.Context, folder string) (string, error) {
	out, err := runGit(ctx, folder, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", gitErrorf("%s is not a git worktree: %w", logredact.Text(folder), err)
	}
	top, err := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	if err != nil {
		return "", gitErrorf("resolving the worktree %s: %w", logredact.Text(folder), startError(err))
	}
	return top, nil
}

// absGitDir is the worktree's git dir, absolute with symlinks resolved —
// what the scripts compute with `git rev-parse --absolute-git-dir` and
// `pwd -P`.
func absGitDir(ctx context.Context, top string) (string, error) {
	out, err := runGit(ctx, top, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", gitErrorf("reading the git dir of %s: %w", logredact.Text(top), startError(err))
	}
	dir, err := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	if err != nil {
		return "", gitErrorf("resolving the git dir of %s: %w", logredact.Text(top), startError(err))
	}
	return dir, nil
}

// enableWorktreeConfig turns extensions.worktreeConfig on (repository-wide;
// harmless on git ≥ 2.20) unless it already is.
func enableWorktreeConfig(ctx context.Context, top string) error {
	on, _, err := gitConfigGet(ctx, top, "--type=bool", "extensions.worktreeConfig")
	if err != nil || on == "true" {
		return err
	}
	if _, err := runGit(ctx, top, "config", "extensions.worktreeConfig", "true"); err != nil {
		return fmt.Errorf("enabling extensions.worktreeConfig: %w", err)
	}
	return nil
}

// absHooks makes a hooks path absolute: a relative core.hooksPath is
// relative to where hooks run, the worktree's top level.
func absHooks(top, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(top, p)
}

// gitConfigGet reads one value; set is false when the key is not set
// (git config's exit code 1).
func gitConfigGet(ctx context.Context, dir string, args ...string) (value string, set bool, err error) {
	out, err := runGit(ctx, dir, append([]string{"config", "--get"}, args...)...)
	if isExit(err, 1) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("git config --get %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimRight(string(out), "\n"), true, nil
}

func isExit(err error, code int) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == code
}

// runGit runs git -C dir args… and returns its stdout; a failure carries
// git's stderr.
func runGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) // #nosec G204 -- fixed binary, explicit args
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return out, gitErrorf("%w: %s", startError(err), logredact.Text(msg))
		}
		return out, startError(err)
	}
	return out, nil
}

// writeHookScripts writes every ClientHookNames script into HooksDir,
// rewriting only those whose content differs.
func writeHookScripts(workspace string) error {
	dir := HooksDir(workspace)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return gitErrorf("creating %s: %w", logredact.Text(dir), err)
	}
	for _, name := range ClientHookNames {
		script, err := hookScript(workspace, name)
		if err != nil {
			return err
		}
		path := filepath.Join(dir, name)
		if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, script) {
			if st, err := os.Stat(path); err == nil && st.Mode().Perm()&0o111 == 0o111 {
				continue
			}
		}
		if err := fsutil.WriteFileAtomic(path, script, 0o755); err != nil {
			return fmt.Errorf("writing the %s hook: %w", name, err)
		}
	}
	return nil
}

// HookCLI is the watchtower the pre-push hook asks whether the owner allowed a
// push it would refuse (`watchman guard push-check`): this program, as in the
// agent hooks. "" = none, and every such push is refused. A Go test program is
// never one: asked, it would run its tests.
var HookCLI = func() string {
	bin, err := os.Executable()
	if err != nil || strings.HasSuffix(bin, ".test") {
		return ""
	}
	return bin
}

// PushAllowed is push-check's whole answer for a push the owner allowed. The
// exit code alone does not count: a watchtower without that verb prints its
// help and ends well.
const PushAllowed = "allowed"

// PushRefused is push-check's whole answer for one he did not; anything else
// is no answer, a check that failed.
const PushRefused = "refused"

// shQuote single-quotes s for POSIX sh.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func hookScript(workspace, name string) ([]byte, error) {
	var b bytes.Buffer
	err := hookTemplate.Execute(&b, map[string]string{
		"Name":    name,
		"Records": shQuote(hooksPrevDir(workspace)),
		"Self":    shQuote(HooksDir(workspace)),
		"Sidecar": shQuote(SidecarPath(workspace)),
		"CLI":     shQuote(HookCLI()),
		"DB":      shQuote(filepath.Join(workspace, "watchtower.db")),
		"Allowed": PushAllowed, "Refused": PushRefused,
	})
	if err != nil {
		return nil, fmt.Errorf("rendering the %s hook: %w", name, err)
	}
	return b.Bytes(), nil
}

// hookTemplate is every hook script. The prelude finds the previous hooks
// directory: the worktree level's own value from its record (matched by
// the git dir), else what the other config levels say now — a relative
// path against the work tree's root (push-to-checkout runs in $GIT_DIR with
// GIT_WORK_TREE set) — else <common dir>/hooks; never its own directory.
//
//nolint:dupword // nested ifs of the script end with fi fi
var hookTemplate = template.Must(template.New("hook").Parse(`#!/bin/sh
# Watchman's {{.Name}} hook, written by watchtower (spec 2026-11-16-watchman-design §5).
# It runs this worktree's previous {{.Name}} hook{{if eq .Name "pre-push"}} after refusing, while the
# session is handed to Watchman, a push to main/master, a tag push, a deletion and a
# non-fast-forward push the owner did not allow{{end}}. Do not edit: it is rewritten.
wm_records={{.Records}}
wm_self={{.Self}}
{{- if eq .Name "push-to-checkout"}}
wm_top=$(cd "${GIT_WORK_TREE:-.}" 2>/dev/null && pwd -P)
{{- else}}
wm_top=$(pwd -P)
{{- end}}
wm_gitdir=$(git rev-parse --absolute-git-dir 2>/dev/null) && wm_gitdir=$(cd "$wm_gitdir" 2>/dev/null && pwd -P) || wm_gitdir=
wm_prev=
for wm_f in "$wm_records"/*; do
	[ -n "$wm_gitdir" ] && [ -f "$wm_f" ] || continue
	wm_gd= wm_h=
	while IFS= read -r wm_l || [ -n "$wm_l" ]; do
		case $wm_l in
		"gitdir "*) wm_gd=${wm_l#gitdir } ;;
		"hooks "*) wm_h=${wm_l#hooks } ;;
		esac
	done < "$wm_f"
	if [ "$wm_gd" = "$wm_gitdir" ]; then
		wm_prev=$wm_h
		break
	fi
done
if [ -z "$wm_prev" ]; then
	wm_tab=$(printf '\t')
	wm_prev=$(git config --show-scope --type=path --get-all core.hooksPath 2>/dev/null |
		while IFS="$wm_tab" read -r wm_s wm_v; do
			[ "$wm_s" = worktree ] || printf '%s\n' "$wm_v"
		done | tail -n 1)
	case $wm_prev in
	"") wm_c=$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null) && wm_prev=$wm_c/hooks ;;
	/*) ;;
	*) wm_prev=$wm_top/$wm_prev ;;
	esac
fi
if [ -n "$wm_prev" ] && [ "$(cd "$wm_prev" 2>/dev/null && pwd -P)" = "$(cd "$wm_self" 2>/dev/null && pwd -P)" ]; then
	wm_prev= # never back into this directory
fi
wm_hook=$wm_prev/{{.Name}}
[ -n "$wm_prev" ] && [ -f "$wm_hook" ] && [ -x "$wm_hook" ] || wm_hook=
{{- if eq .Name "pre-push"}}
wm_sidecar={{.Sidecar}}
wm_in=$(mktemp "${TMPDIR:-/tmp}/watchman-pre-push.XXXXXX") || exit 1
trap 'rm -f "$wm_in" "$wm_in.say"' EXIT
cat > "$wm_in"
# Armed: a sidecar worktree has this push's git dir (whatever the cwd or
# --work-tree). Cannot tell: refuse what an armed session may not push.
wm_armed=
if [ -e "$wm_sidecar" ] && [ ! -r "$wm_sidecar" ]; then
	wm_armed=1
elif [ -e "$wm_sidecar" ]; then
	while IFS= read -r wm_l || [ -n "$wm_l" ]; do
		case $wm_l in
		"worktree "*)
			if [ -z "$wm_gitdir" ]; then
				wm_armed=1
				break
			fi
			wm_wgd=$(unset $(git rev-parse --local-env-vars); cd "${wm_l#worktree }" 2>/dev/null && git rev-parse --absolute-git-dir 2>/dev/null) || continue
			wm_wgd=$(cd "$wm_wgd" 2>/dev/null && pwd -P) || continue
			if [ "$wm_wgd" = "$wm_gitdir" ]; then
				wm_armed=1
				break
			fi
			;;
		esac
	done < "$wm_sidecar"
fi
# The owner may have allowed this very push: its worktree, remote, refs and
# commits. 1 = he did not, 2 = no answer (within about 5 s). A third argument
# --look leaves his yes unused.
wm_allowed() {
	wm_cli={{.CLI}}
	[ -n "$wm_cli" ] && [ -x "$wm_cli" ] && [ -n "$wm_gitdir" ] || return 1
	"$wm_cli" watchman guard push-check ${3:+"$3"} --db={{.DB}} --git-dir="$wm_gitdir" --remote="$1" --url="$2" < "$wm_in" > "$wm_in.say" 2>/dev/null &
	wm_pid=$! wm_n=0
	while kill -0 "$wm_pid" 2>/dev/null; do
		if [ "$wm_n" -ge 50 ]; then
			kill -9 "$wm_pid" 2>/dev/null
			wait "$wm_pid" 2>/dev/null
			return 2
		fi
		wm_n=$((wm_n + 1))
		sleep 0.1
	done
	wait "$wm_pid" 2>/dev/null
	case "$?$(cat "$wm_in.say")" in
	"0{{.Allowed}}") return 0 ;;
	*[0-9]"{{.Refused}}") return 1 ;;
	esac
	return 2
}
# Ends the push unless wm_allowed says yes; same arguments.
wm_need() {
	wm_allowed "$@"
	wm_no=$?
	[ "$wm_no" -ne 0 ] || return 0
	echo "Parked for the owner: $wm_why. This session is handed to Watchman; continue with other work." >&2
	if [ "$wm_no" -eq 2 ]; then
		echo "Watchman: the owner's answer to this push could not be checked. It is not a no: run the same push once more." >&2
	else
		# A push the guard let run meets only this hook; named, the
		# guard asks the owner.
		wm_hint "$1" >&2
	fi
	exit 1
}
# The push itself asks to replace what the server has: --force, -f, a leading +.
wm_asked_force() {
	set -f
	for wm_w in $(ps -o args= -p "$PPID" 2>/dev/null); do
		case $wm_w in
		--force*) return 0 ;;
		--*) ;;
		-*f* | +*) return 0 ;;
		esac
	done
	return 1
}
# What to do about the refused ref: the name the guard asks the owner about, or
# to take in what the server has. A forced push is named only to who asked for
# one, over commits this repository knows. Nothing for a push to an address or a
# name it cannot repeat.
wm_hint() {
	case "$1$wm_rref$wm_lref" in *[!A-Za-z0-9._/@+-]*) [ "$wm_lref" = "(delete)" ] || return 0 ;; esac
	case "$1$wm_rref" in *[!A-Za-z0-9._/@+-]*) return 0 ;; esac
	case $1 in */*) return 0 ;; esac
	wm_to=${wm_rref#refs/heads/} wm_from=${wm_lref#refs/heads/} wm_f=
	if [ "$wm_lref" = "(delete)" ]; then
		echo "Watchman: run this push on its own as git push $1 :$wm_rref."
		return 0
	fi
	case $wm_rsha in
	*[!0]*)
		if [ "$wm_rref" = "$wm_to" ] || ! git merge-base --is-ancestor "$wm_rsha" "$wm_lsha" 2>/dev/null; then
			if git cat-file -e "$wm_rsha" 2>/dev/null && (wm_asked_force); then
				wm_f="--force "
			elif [ "$wm_rref" = "$wm_to" ]; then
				echo "Watchman: the server already has the tag ${wm_rref#refs/tags/}. Give yours another name."
				return 0
			else
				echo "Watchman: the server has newer commits. Run git fetch, bring them into your branch, then push again."
				return 0
			fi
		fi
		;;
	esac
	case "$wm_lref $wm_rref" in
	"refs/tags/${wm_rref#refs/tags/} "*) echo "Watchman: run this push on its own as git push $wm_f$1 tag ${wm_rref#refs/tags/}." ;;
	"refs/"*" refs/tags/"*) echo "Watchman: run this push on its own as git push $wm_f$1 $wm_lref:$wm_rref." ;;
	"refs/heads/"*" refs/heads/"* | "HEAD refs/heads/"*)
		[ "$wm_from" = "$wm_to" ] || wm_to=$wm_from:$wm_to
		if [ -n "$wm_f" ]; then
			echo "Watchman: run this push on its own as git push --force $1 $wm_to."
		else
			echo "Watchman: this push needs the owner's yes. Run it again as git push $1 $wm_to."
		fi
		;;
	esac
}
if [ -n "$wm_armed" ]; then
	wm_why=
	while read -r wm_lref wm_lsha wm_rref wm_rsha; do
		[ -n "$wm_rref" ] || continue
		wm_why=
		case $wm_rref in
		refs/heads/main | refs/heads/master) wm_why="a push to ${wm_rref#refs/heads/}" ;;
		refs/tags/*) wm_why="a tag push ($wm_rref)" ;;
		esac
		if [ -z "$wm_why" ]; then
			case $wm_lsha in
			*[!0]*) ;;
			*) wm_why="deleting $wm_rref" ;;
			esac
		fi
		if [ -z "$wm_why" ]; then
			case $wm_rsha in
			*[!0]*) git merge-base --is-ancestor "$wm_rsha" "$wm_lsha" 2>/dev/null || wm_why="a non-fast-forward push to $wm_rref" ;;
			esac
		fi
		[ -z "$wm_why" ] || break # the answer is about the whole push
	done < "$wm_in"
	if [ -n "$wm_why" ]; then
		if [ -n "$wm_hook" ]; then
			# The previous hook may upload, so not before the yes; the yes
			# is used up only once that hook has passed.
			wm_need "$1" "$2" --look
			"$wm_hook" "$@" < "$wm_in" || exit $?
		fi
		wm_need "$1" "$2"
		exit 0
	fi
fi
[ -n "$wm_hook" ] || exit 0
"$wm_hook" "$@" < "$wm_in"
exit $?
{{- else if eq .Name "push-to-checkout"}}
[ -z "$wm_hook" ] || exec "$wm_hook" "$@"
# No previous hook: what git does without one — refuse a dirty worktree,
# else check the pushed commit out (from the empty tree on an unborn HEAD).
if git rev-parse -q --verify HEAD > /dev/null; then
	wm_head=HEAD
else
	wm_head=$(git hash-object -t tree /dev/null) || exit 1
fi
git update-index -q --ignore-submodules --refresh
git diff-files --quiet --ignore-submodules -- || { echo "Working directory has unstaged changes" >&2; exit 1; }
git diff-index --quiet --cached --ignore-submodules "$wm_head" -- || { echo "Working directory has staged changes" >&2; exit 1; }
exec git read-tree -u -m "$wm_head" "$1"
{{- else}}
[ -z "$wm_hook" ] || exec "$wm_hook" "$@"
exit 0
{{- end}}
`))
