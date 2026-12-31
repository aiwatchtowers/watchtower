package gitbin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// repositoryEnv are the variables that point git at a repository other than
// the one dir is in; an inherited one (a hook's or another tool's shell)
// is dropped.
var repositoryEnv = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_PREFIX",
}

// The workbench folder is the owner's to bind, not ours to trust: its
// .git/config may name commands git runs on its own (core.fsmonitor on
// every status-like read, core.hooksPath, a gpg.program behind
// log.showSignature). A command-line -c outranks the repository's config
// and reaches git's own child processes (submodules) too.
var (
	ownerConfig = []string{"-c", "core.fsmonitor=false"}
	readConfig  = []string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "log.showSignature=false"}
)

// ReadArgs is a background read's argv: no fsmonitor command, no hook, no
// signature check. It does not stop the folder's filter drivers — a read of
// file content (status, ls-files, diff) uses ReadArgsIn. Callers producing a
// diff also pass --no-ext-diff and --no-textconv themselves.
func ReadArgs(args ...string) []string { return append(slices.Clone(readConfig), args...) }

// filterDriverKeys matches the config keys that name a command run on file
// content: a filter driver's (a .gitattributes `filter=<x>` makes status,
// ls-files or a diff run filter.<x>.clean or .process on the folder's
// files), and a git-lfs extension's, which the owner's own git-lfs reads
// from the repository's config.
const filterDriverKeys = `^(filter\..*\.(clean|smudge|process)|lfs\.extension\..*\.(clean|smudge))$`

// ErrFilterGuard is what ReadArgsIn wraps when it cannot switch the
// folder's filter drivers off — the listing failed, or a key -c cannot
// override — so the read is refused rather than run unprotected.
var ErrFilterGuard = errors.New("the folder's filter drivers could not be switched off")

// ReadArgsIn is ReadArgs for a read in dir. When the subcommand reads file
// content (contentReads), it also blanks every filter driver and git-lfs
// extension command the folder's config names (lifting a driver's
// `required`, so the read still answers), each key read fresh for this
// call. Only the global and system scopes are the owner's and left alone;
// everything else — the repository's config and its includes, an
// inherited -c — is the folder's. So a repository-local `filter.lfs.*`
// (`git lfs install --local`) is blanked too, and in such a repository an
// lfs file whose stat changed may read as modified. Listing config runs no
// filter. An error fails the read rather than run it unprotected.
func ReadArgsIn(ctx context.Context, bin, dir string, args ...string) ([]string, error) {
	return readArgsPinned(ctx, bin, dir, "", args)
}

// ReadArgsInGitDir is ReadArgsIn for a read that names its repository
// (#2414 item 10): git runs with --git-dir=gitDir after the guard, and the
// filter drivers it blanks are listed from that very git dir — its config,
// config.worktree included — not from whatever repository dir is in.
func ReadArgsInGitDir(ctx context.Context, bin, dir, gitDir string, args ...string) ([]string, error) {
	if gitDir == "" {
		return nil, fmt.Errorf("%w: a pinned read names no git dir", ErrFilterGuard)
	}
	return readArgsPinned(ctx, bin, dir, gitDir, args)
}

// readArgsPinned is the guard, the filter overrides when args read content,
// then --git-dir=gitDir when set, then args.
func readArgsPinned(ctx context.Context, bin, dir, gitDir string, args []string) ([]string, error) {
	argv := slices.Clone(readConfig)
	if readsContent(args) {
		overrides, err := filterOverrides(ctx, bin, dir, gitDir)
		if err != nil {
			return nil, err
		}
		argv = append(argv, overrides...)
	}
	if gitDir != "" {
		argv = append(argv, "--git-dir="+gitDir)
	}
	return append(argv, args...), nil
}

// contentReads are the subcommands that can run a filter driver on the
// folder's files (add runs clean filters while it stages, write-tree when it
// re-checks a racy index entry, hash-object while it hashes, apply while it
// reads and writes the work-tree file — the reviewer's Undo); log, show and
// diff-tree only with a patch.
var contentReads = []string{"status", "ls-files", "check-ignore", "diff", "diff-files", "diff-index", "add", "write-tree",
	"apply", "hash-object"}

// readsContent: args (subcommand first) may run a filter driver.
func readsContent(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "log", "show", "diff-tree":
		return slices.ContainsFunc(args[1:], func(a string) bool { return a == "-p" || a == "--patch" || a == "-u" })
	}
	return slices.Contains(contentReads, args[0])
}

// filterOverrides lists the filter driver and lfs extension keys outside
// the global and system scopes as `-c <key>=` pairs, plus
// `-c filter.<x>.required=false` per filter driver. gitDir, when set, is
// the repository the listing reads (--git-dir), not the one git would find
// from dir: the config, config.worktree included, of exactly that git dir.
func filterOverrides(ctx context.Context, bin, dir, gitDir string) ([]string, error) {
	fields, err := listConfig(ctx, bin, dir, gitDir, filterDriverKeys, "--name-only")
	if err != nil || fields == nil {
		return nil, err
	}
	return overridesFor(fields)
}

// listConfig is `git config --show-scope -z [extra] --get-regexp keys`,
// split at its NULs; nil when no key is set. With --name-only the fields
// are scope, key, …; without it scope, key NL value.
func listConfig(ctx context.Context, bin, dir, gitDir, keys string, extra ...string) ([]string, error) {
	args := append(append([]string{"config", "--show-scope", "-z"}, extra...), "--get-regexp", keys)
	if gitDir != "" {
		args = append([]string{"--git-dir=" + gitDir}, args...)
	}
	stdout, stderr, err := Exec(ctx, dir, nil, bin, ReadArgs(args...)...)
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr) && exitErr.ExitCode() == 1:
		return nil, nil // no filter driver configured
	case err != nil:
		return nil, fmt.Errorf("%w: listing them: %w: %s", ErrFilterGuard, err, stderr)
	}
	// -z: scope NUL key NUL (or key NL value NUL), per entry.
	return strings.Split(strings.TrimSuffix(string(stdout), "\x00"), "\x00"), nil
}

// standardLFS is git-lfs's own value of each filter.lfs driver key (`git
// lfs install`): an unattended checkout keeps a key whose winning value is
// exactly it (spec 2026-12-02 §2a, D4). A planted command changes the
// value, so it never passes. (`filter.lfs.required` names no command and is
// never listed: filterDriverKeys.)
var standardLFS = map[string]string{
	"filter.lfs.clean":   "git-lfs clean -- %f",
	"filter.lfs.smudge":  "git-lfs smudge -- %f",
	"filter.lfs.process": "git-lfs filter-process",
}

// unattendedCheckoutKeys is filterDriverKeys plus what an unattended
// checkout must also see in the folder's own config: the git-lfs keys that
// name a program git-lfs runs while it smudges an object it has not cached
// (a custom transfer agent, and the one it uses for every transfer), the
// network helpers git-lfs asks then (credential helpers, the ssh command,
// the askpass program), and every include (include.path, includeIf: what
// they bring in may differ, or appear, inside the new worktree). Keys are
// matched as git canonicalises them: section and name lowercased.
const unattendedCheckoutKeys = `^(filter\..*\.(clean|smudge|process)|lfs\.extension\..*\.(clean|smudge)|` +
	`lfs\.customtransfer\..*\.(path|args)|lfs\.standalonetransferagent|` +
	`credential\.helper|credential\..*\.helper|core\.sshcommand|core\.askpass|include\.path|includeif\..*)$`

// ErrRepositoryInclude is what UnattendedCheckoutArgsIn wraps (with
// ErrFilterGuard) when the folder's own config includes another file
// (include.path or includeIf): a conditional include may hold only inside
// the new worktree (onbranch:<branch>, gitdir:…/worktrees/…), and a plain
// one may name a file that is missing now or relative to the worktree, so
// what it brings in — a filter driver — is not what the listing from the
// folder saw (spec 2026-12-02 §2a).
var ErrRepositoryInclude = errors.New("the repository's own git config includes another file (include or includeIf); Watchman does not make worktrees in it unattended")

// isCredentialHelper: key is credential.helper or credential.<url>.helper.
// git keeps one helper list for a URL across both forms, in config order;
// an empty value clears all of it.
func isCredentialHelper(key string) bool {
	return key == "credential.helper" || strings.HasPrefix(key, "credential.") && strings.HasSuffix(key, ".helper")
}

// unattendedOverrides turns a listing with values (scope, key NL value, …,
// in git's order: system, global, local, worktree, command — the last
// definition of a key wins) of unattendedCheckoutKeys into the `-c` pairs
// of an unattended checkout. Only keys defined outside the owner's global
// and system config are acted on:
//   - an include.path or includeIf refuses the checkout (ErrRepositoryInclude);
//   - a standardLFS key whose winning value is exactly the standard one is
//     kept, so an earlier odd definition a later standard one overrides
//     does not blank LFS and a later odd one always blanks it (a key
//     listed without a value, a bare boolean, is never standard);
//   - any credential helper of the folder's (either form) clears git's
//     helper list once (`credential.helper=`), and every helper of the
//     owner's, of either form, is set again after it in listing order;
//   - core.sshCommand gets the owner's winning value back, or git's
//     default `ssh`; core.askPass the owner's, or empty (git then runs no
//     askpass program at all);
//   - a git-lfs transfer agent is blanked;
//   - every other key (a filter driver, a git-lfs extension) is blanked as
//     overridesFor blanks it.
//
// A key `-c` cannot express refuses (ErrFilterGuard).
func unattendedOverrides(fields []string) ([]string, error) {
	type def struct {
		key      string
		owner    bool // global or system
		value    string
		hasValue bool
	}
	var all []def
	byKey := map[string][]def{}
	var order []string
	for i := 0; i+1 < len(fields); i += 2 {
		key, value, hasValue := strings.Cut(fields[i+1], "\n")
		d := def{key: key, owner: fields[i] == "global" || fields[i] == "system", value: value, hasValue: hasValue}
		if byKey[key] == nil {
			order = append(order, key)
		}
		byKey[key] = append(byKey[key], d)
		all = append(all, d)
	}
	ownerValue := func(ds []def) (string, bool) {
		v, ok := "", false
		for _, d := range ds {
			if d.owner && d.hasValue {
				v, ok = d.value, true
			}
		}
		return v, ok
	}
	var drivers, out []string
	clearHelpers := false
	for _, key := range order {
		ds := byKey[key]
		if !slices.ContainsFunc(ds, func(d def) bool { return !d.owner }) {
			continue // the owner's alone
		}
		if key == "include.path" || strings.HasPrefix(key, "includeif.") {
			return nil, fmt.Errorf("%w (%s; %w)", ErrRepositoryInclude, key, ErrFilterGuard)
		}
		last := ds[len(ds)-1]
		if want, ok := standardLFS[key]; ok && last.hasValue && last.value == want {
			continue
		}
		if !strings.HasPrefix(key, "filter.") && !strings.HasPrefix(key, "lfs.extension.") && strings.ContainsAny(key, "=\n") {
			return nil, fmt.Errorf("%w: the folder's git config names a key git -c cannot override: %q", ErrFilterGuard, key)
		}
		switch {
		case isCredentialHelper(key):
			clearHelpers = true
		case key == "core.sshcommand":
			v, ok := ownerValue(ds)
			if !ok {
				v = "ssh"
			}
			out = append(out, "-c", key+"="+v)
		case key == "core.askpass":
			v, _ := ownerValue(ds)
			out = append(out, "-c", key+"="+v)
		case key == "lfs.standalonetransferagent" || strings.HasPrefix(key, "lfs.customtransfer."):
			out = append(out, "-c", key+"=")
		default:
			drivers = append(drivers, "local", key)
		}
	}
	if clearHelpers {
		out = append(out, "-c", "credential.helper=")
		for _, d := range all {
			if d.owner && d.hasValue && isCredentialHelper(d.key) {
				if strings.ContainsAny(d.key, "=\n") {
					return nil, fmt.Errorf("%w: the owner's credential helper key cannot be set again with git -c: %q", ErrFilterGuard, d.key)
				}
				out = append(out, "-c", d.key+"="+d.value)
			}
		}
	}
	blanks, err := overridesFor(drivers)
	if err != nil {
		return nil, err
	}
	return append(blanks, out...), nil
}

// UnattendedCheckoutArgsIn is the argv of a worktree add (and the checkout
// it implies) no owner is watching — a place Watchman makes for a session
// it starts or a branch it fixes (spec 2026-12-02 §2a): ReadArgs' guard (no
// hook, no fsmonitor, no signature check), the folder's
// core.alternateRefsCommand off (noAlternateRefsCommand: a partial clone's
// lazy fetch negotiates), plus unattendedOverrides over dir's config: every
// filter driver, git-lfs extension and git-lfs transfer agent outside the
// owner's global and system config blanked (spare work's rule), except a
// filter.lfs driver key whose winning value is git-lfs's standard one, so
// a local `git lfs install` still checks real content out; the folder's
// own credential helpers, ssh command and askpass program replaced by the
// owner's (a kept git-lfs may fetch an uncached object with them); and a
// folder whose own config includes another file refused
// (ErrRepositoryInclude). Run it with ExecUnattendedCheckout. A leading
// `-c k=v` pair of the caller's stays first, so the guard's pairs win over
// it. An error refuses the checkout rather than run it unprotected.
func UnattendedCheckoutArgsIn(ctx context.Context, bin, dir string, args ...string) ([]string, error) {
	var lead []string
	for len(args) > 1 && args[0] == "-c" {
		lead, args = append(lead, args[0], args[1]), args[2:]
	}
	fields, err := listConfig(ctx, bin, dir, "", unattendedCheckoutKeys)
	if err != nil {
		return nil, err
	}
	overrides, err := unattendedOverrides(fields)
	if err != nil {
		return nil, err
	}
	argv := append(lead, readConfig...)
	argv = append(argv, noAlternateRefsCommand...)
	argv = append(argv, overrides...)
	return append(argv, args...), nil
}

// ExecUnattendedCheckout runs an UnattendedCheckoutArgsIn argv like Exec,
// with the transport hardening of a fetch that leaves the owner's
// credentials alone — git's own transports limited to http, https and ssh
// (unattendedProtocols: a partial clone's lazy fetch never runs an `ext::`
// command, reads a path remote, or goes over git://, where the folder's
// core.gitProxy command would run and `-c` cannot override it) — in its
// own process group, killed whole when ctx ends. The owner's credential
// helpers, ssh agent and Keychain stay reachable. GIT_ALLOW_PROTOCOL binds
// git's transports only: a kept standard git-lfs downloads over its own
// HTTP client from its normal endpoint with the owner's credentials (the
// standard-LFS exception, D4).
func ExecUnattendedCheckout(ctx context.Context, dir, name string, args ...string) (stdout, stderr []byte, err error) {
	inherited, set := os.LookupEnv("GIT_ALLOW_PROTOCOL")
	return run(ctx, dir, []string{unattendedProtocols(inherited, set)}, nil, true, name, args...)
}

// unattendedProtocols is the GIT_ALLOW_PROTOCOL of an unattended checkout:
// http, https and ssh, narrowed to the daemon's own GIT_ALLOW_PROTOCOL when
// that is set (inherited, set) — the owner's policy is never widened. An
// empty result stays empty: git then allows no transport (fail closed).
func unattendedProtocols(inherited string, set bool) string {
	allowed := []string{"http", "https", "ssh"}
	if set {
		owner := strings.Split(inherited, ":")
		allowed = slices.DeleteFunc(allowed, func(p string) bool { return !slices.Contains(owner, p) })
	}
	return "GIT_ALLOW_PROTOCOL=" + strings.Join(allowed, ":")
}

// overridesFor turns `git config --show-scope -z --name-only` fields (scope,
// key, scope, key, …) into the `-c` pairs that blank every key set outside
// the owner's global and system config.
func overridesFor(fields []string) ([]string, error) {
	var out []string
	lifted := map[string]bool{}
	for i := 0; i+1 < len(fields); i += 2 {
		scope, key := fields[i], fields[i+1]
		if scope == "global" || scope == "system" {
			continue
		}
		// -c splits at the first '=': a key holding one could not be blanked.
		isFilter := strings.HasPrefix(key, "filter.")
		if strings.ContainsAny(key, "=\n") || !isFilter && !strings.HasPrefix(key, "lfs.extension.") {
			return nil, fmt.Errorf("%w: the folder's git config names a filter driver key git -c cannot override: %q", ErrFilterGuard, key)
		}
		out = append(out, "-c", key+"=")
		name := key[:strings.LastIndex(key, ".")]
		if isFilter && !lifted[name] {
			lifted[name] = true
			out = append(out, "-c", name+".required=false")
		}
	}
	return out, nil
}

// BackgroundWriteArgsIn is the argv of a write Watchtower runs on its own
// in dir — no owner asked for it and no session of the owner's owns what it
// writes (the automatic cleanup's repository pass, #2402): ReadArgs' guard
// (no hook — a reference-transaction hook on a ref delete included —, no
// fsmonitor, no signature check), and for a write that inspects a work
// tree's content (`worktree remove <path>` checks it for changes) every
// filter driver blanked that either dir or the target worktree sees — the
// target's own config.worktree and includes included. gitDir, when set, is
// the repository the caller checked, named with --git-dir so git never
// discovers another one from dir. With gitDir set the filter listings are
// pinned the same way (#2414 item 10): the folder's reads gitDir's config,
// the target's reads the target's admin dir under gitDir (its
// config.worktree, the one `worktree remove`'s check of it uses), found
// from gitDir's own records (pinnedAdminDir) — never through the target's
// checkout, whose mount may have been swapped since the caller looked at
// it. An error refuses the write rather than run it unprotected. A write
// that checks files out into a work tree (`checkout`, `read-tree`,
// `worktree add` — a workbench's spare worktree, #2544) blanks every filter
// driver dir sees.
func BackgroundWriteArgsIn(ctx context.Context, bin, dir, gitDir string, args ...string) ([]string, error) {
	argv := slices.Clone(readConfig)
	if len(args) > 0 && (args[0] == "checkout" || args[0] == "read-tree") || len(args) > 1 && args[0] == "worktree" && args[1] == "add" {
		overrides, err := filterOverrides(ctx, bin, dir, gitDir)
		if err != nil {
			return nil, err
		}
		argv = append(argv, overrides...)
	}
	if len(args) > 2 && args[0] == "worktree" && args[1] == "remove" {
		seen := map[string]bool{}
		target := args[len(args)-1]
		for _, from := range []string{dir, target} {
			listDir, pin := from, gitDir
			if from == target && gitDir != "" {
				admin, err := pinnedAdminDir(gitDir, absIn(dir, target))
				if err != nil {
					return nil, err
				}
				listDir, pin = dir, admin
			}
			if from == target && gitDir == "" {
				// A target whose directory is gone (a prunable worktree) has
				// no checkout a filter could run in: only its own lookup is
				// skipped, the folder's stays (final review residual R1). Any
				// other failure to see it still refuses the write below. Only
				// for a write that names no repository (an unattended session
				// apply): one that names the repository it checked (the
				// repository pass) refuses a target that vanished since (Q1).
				if _, err := os.Lstat(absIn(dir, target)); errors.Is(err, fs.ErrNotExist) {
					continue
				}
			}
			overrides, err := filterOverrides(ctx, bin, listDir, pin)
			if err != nil {
				return nil, err
			}
			for i := 0; i+1 < len(overrides); i += 2 {
				if !seen[overrides[i+1]] {
					seen[overrides[i+1]] = true
					argv = append(argv, overrides[i], overrides[i+1])
				}
			}
		}
	}
	if gitDir != "" {
		argv = append(argv, "--git-dir="+gitDir)
	}
	return append(argv, args...), nil
}

// absIn is path read against dir, as git reads a relative argument.
func absIn(dir, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(dir, path)
}

// pinnedAdminDir is the admin dir (<gitDir>/worktrees/<name>) whose gitdir
// record names target's .git, both sides symlink-resolved; the record is
// relative to the admin dir under worktree.useRelativePaths. A target that
// is gone, cannot be resolved, or that no record names is an error (the
// write is refused): a target that vanished since the caller's check — an
// unmounted checkout — is never removed on the strength of a stale record.
// So is a target two records name (which config would git use?), and a
// record in an admin dir that is not a small regular file
// (readGitdirRecord), and any entry of worktrees/ that is neither a
// directory nor a regular file (a symlink): fail closed. A regular file
// there (.DS_Store) is no admin dir and is skipped.
func pinnedAdminDir(gitDir, target string) (string, error) {
	want, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", fmt.Errorf("%w: resolving the worktree %s: %w", ErrFilterGuard, target, err)
	}
	base := filepath.Join(gitDir, "worktrees")
	entries, err := os.ReadDir(base)
	if err != nil {
		return "", fmt.Errorf("%w: reading %s: %w", ErrFilterGuard, base, err)
	}
	found := ""
	for _, e := range entries {
		switch {
		case e.Type().IsRegular():
			continue // a file beside the admin dirs (.DS_Store): no admin dir
		case !e.IsDir():
			// A symlink (or FIFO, socket) where an admin dir could be:
			// which admin dir git reads through it is not ours to guess.
			return "", fmt.Errorf("%w: %s is not a directory", ErrFilterGuard, filepath.Join(base, e.Name()))
		}
		admin := filepath.Join(base, e.Name())
		b, err := readGitdirRecord(filepath.Join(admin, "gitdir"))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue // not an admin dir: no record
		case err != nil:
			return "", fmt.Errorf("%w: reading %s: %w", ErrFilterGuard, filepath.Join(admin, "gitdir"), err)
		}
		dotGit := absIn(admin, strings.TrimSpace(string(b)))
		root, err := filepath.EvalSymlinks(filepath.Dir(dotGit))
		if err != nil || root != want {
			continue // a broken (prunable) record, or another worktree's
		}
		if found != "" {
			return "", fmt.Errorf("%w: two worktree records of %s name %s: %s and %s", ErrFilterGuard, gitDir, target, found, admin)
		}
		found = admin
	}
	if found == "" {
		return "", fmt.Errorf("%w: no worktree of %s is recorded at %s", ErrFilterGuard, gitDir, target)
	}
	return found, nil
}

// maxGitdirRecord bounds a gitdir record: a path and a newline.
const maxGitdirRecord = 64 << 10

// errNotGitdirRecord: the gitdir entry is not a regular file of at most
// maxGitdirRecord bytes.
var errNotGitdirRecord = errors.New("not a small regular file")

// readGitdirRecord reads path only when it is a regular file of at most
// maxGitdirRecord bytes, opened without following a symlink and without
// blocking (a FIFO in its place never stalls the read), and still the file
// Lstat saw. A missing file is fs.ErrNotExist.
func readGitdirRecord(path string) ([]byte, error) {
	lfi, err := os.Lstat(path)
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller names the file
	}
	if !lfi.Mode().IsRegular() || lfi.Size() > maxGitdirRecord {
		return nil, errNotGitdirRecord
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller names the file
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller names the file
	}
	if !fi.Mode().IsRegular() || !os.SameFile(lfi, fi) {
		return nil, errNotGitdirRecord
	}
	body, err := io.ReadAll(io.LimitReader(f, maxGitdirRecord+1))
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller names the file
	}
	if len(body) > maxGitdirRecord {
		return nil, errNotGitdirRecord
	}
	return body, nil
}

// OwnerArgs is the argv of a command the owner asked for (a branch switch):
// the repository's hooks run, as they would from a terminal; the fsmonitor
// command, which no command needs, never does.
func OwnerArgs(args ...string) []string { return append(slices.Clone(ownerConfig), args...) }

// Exec runs name (git at the path Locate found, or another tool such as gh
// from PATH) in dir, feeding it stdin (nil = none), and returns its stdout,
// its trimmed stderr and exec's error (an *exec.ExitError for a non-zero exit). The process is
// kept non-interactive: no optional locks, no credential or gh prompt, no
// editor, C locale, and no inherited repository variables. Exec does not
// locate git: a bare "git" would be a PATH lookup that can find the shim,
// so callers pass Locate's path.
func Exec(ctx context.Context, dir string, stdin []byte, name string, args ...string) (stdout, stderr []byte, err error) {
	return ExecEnv(ctx, dir, nil, stdin, name, args...)
}

// fetchConfig keeps a background fetch from running a command, on top of
// readConfig: an empty credential.helper clears every helper configured
// before it — the folder's, the owner's global osxkeychain or gh, which
// read the Keychain and can raise a system dialog —, the folder's
// core.alternateRefsCommand (run through the shell while negotiating when
// the repository has alternates) becomes `true`, and a stalled HTTP
// transfer gives up on its own. (A remote's uploadpack is not overridable
// by -c: the caller passes --upload-pack.)
var fetchConfig = slices.Concat([]string{"-c", "credential.helper="}, noAlternateRefsCommand,
	[]string{"-c", "http.lowSpeedLimit=1", "-c", "http.lowSpeedTime=10"})

// noAlternateRefsCommand makes the folder's core.alternateRefsCommand (run
// through the shell while negotiating, when the repository has alternates)
// `true`: a fetch's, and an unattended checkout's lazy one.
var noAlternateRefsCommand = []string{"-c", "core.alternateRefsCommand=true"}

// networkProtocols keeps git to the network transports: an `ext::` URL or
// a remote helper the folder's config allows would run a command, and a
// path remote would read any folder on the Mac.
const networkProtocols = "GIT_ALLOW_PROTOCOL=git:http:https:ssh"

// FetchArgs is a background `git fetch` argv: ReadArgs plus fetchConfig.
func FetchArgs(args ...string) []string {
	return append(append(slices.Clone(readConfig), fetchConfig...), args...)
}

// fetchEnv keeps the network side of a fetch from ever asking anyone:
// ssh in batch mode (a key under a passphrase fails instead of prompting)
// with a connect timeout, no askpass program from anywhere (an empty
// GIT_ASKPASS outranks core.askPass and SSH_ASKPASS), no proxy command,
// and only the network transports: an `ext::` URL or a remote helper the
// folder's config allows would run a command, and a path remote would read
// any folder on the Mac — one macOS guards would raise a privacy prompt
// attributed to Watchtower.
var fetchEnv = []string{
	"GIT_SSH_COMMAND=" + batchSSH,
	"GIT_ASKPASS=", "SSH_ASKPASS=", "SSH_ASKPASS_REQUIRE=never",
	"GIT_PROXY_COMMAND=",
	networkProtocols,
}

// batchSSH is every fetch's ssh: no prompt of its own, a connect timeout.
const batchSSH = "ssh" + quietSSH

// quietSSH keeps OpenSSH from asking and from waiting for a dead host.
const quietSSH = " -o BatchMode=yes -o ConnectTimeout=10"

// unattendedSSH is the ssh of a fetch nobody asked for (the Desktop's
// automatic one): no ssh agent — a password manager's agent or `ssh-add -c`
// shows its own approval prompt when asked to sign —, on Apple's ssh no
// Keychain lookup of a key's passphrase, and no jump host or proxy command
// from ~/.ssh/config (that hop is a second ssh, or any program, that our
// options never reach). Only an unencrypted key on disk can sign in, to a
// directly reachable host. Command-line options win over ~/.ssh/config;
// IgnoreUnknown=* (quoted: git runs the command through sh) keeps a non-Apple ssh, and a config listing keywords it
// does not know, working.
var unattendedSSH = []string{
	"GIT_SSH_COMMAND=" + batchSSH + " -o IdentityAgent=none -o ProxyJump=none -o ProxyCommand=none" +
		" -o 'IgnoreUnknown=*' -o UseKeychain=no",
	"SSH_AUTH_SOCK=",
}

// ExecFetch runs a fetch argv (FetchArgs) like Exec, with fetchEnv on top,
// in its own process group: when ctx ends the whole group is killed — git's
// ssh or remote-http child included — not git alone. unattended (a fetch
// the owner did not ask for just now) also keeps ssh away from the ssh
// agent and the Keychain (unattendedSSH).
func ExecFetch(ctx context.Context, dir string, unattended bool, name string, args ...string) (stdout, stderr []byte, err error) {
	env := fetchEnv
	if unattended {
		env = append(slices.Clone(fetchEnv), unattendedSSH...)
	}
	return run(ctx, dir, env, nil, true, name, args...)
}

// ownerNetworkEnv is the network side of a fetch, ls-remote or push the
// owner started (a coach Accept or Roll Back): never a prompt — no
// terminal (Exec's GIT_TERMINAL_PROMPT=0), no askpass from anywhere, ssh in
// batch mode — but, unlike fetchEnv, the owner's ssh agent stays reachable,
// and a path remote is allowed (the owner's own origin; ext:: and remote
// helpers stay out).
var ownerNetworkEnv = []string{
	"GIT_SSH_COMMAND=" + batchSSH,
	"GIT_ASKPASS=", "SSH_ASKPASS=", "SSH_ASKPASS_REQUIRE=never",
	"GIT_PROXY_COMMAND=",
	"GIT_ALLOW_PROTOCOL=git:http:https:ssh:file",
}

// ownerNetworkArgs is the argv ExecOwnerNetwork runs: ReadArgs (no hook,
// no fsmonitor) plus the owner's credentials for an https remote — every
// configured helper cleared, then gh at ghPath as the only one (`gh auth
// git-credential`, the login `gh auth status` checks); an ssh remote never
// asks a credential helper. The folder's alternateRefsCommand never runs,
// and a stalled HTTP transfer gives up on its own.
func ownerNetworkArgs(ghPath string, args ...string) []string {
	argv := slices.Clone(readConfig)
	argv = append(argv,
		"-c", "credential.helper=",
		"-c", "credential.helper=!"+shellQuote(ghPath)+" auth git-credential",
		"-c", "core.alternateRefsCommand=true",
		"-c", "http.lowSpeedLimit=1", "-c", "http.lowSpeedTime=10")
	if target, ok := pushTarget(args); ok {
		// Since git 2.56 a push to a URL updates the remote-tracking refs of
		// the one configured remote whose URL matches it (its fetch
		// refspec); a second, command-line-only remote of the same URL
		// leaves no unique match, so no local ref of the folder moves.
		argv = append(argv, "-c", "remote."+pushGuardRemote+".url="+target)
	}
	return append(argv, args...)
}

// pushGuardRemote names the command-line-only remote ownerNetworkArgs adds
// to a push; it is never written to any config.
const pushGuardRemote = "watchtower-push-target"

// pushTarget is the repository a push names: its first argument that is
// not an option (options take their values in the --opt=value form).
func pushTarget(args []string) (string, bool) {
	if len(args) == 0 || args[0] != "push" {
		return "", false
	}
	for _, a := range args[1:] {
		if !strings.HasPrefix(a, "-") {
			return a, true
		}
	}
	return "", false
}

// shellQuote quotes s for sh (git runs a `!` credential helper through it).
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ExecOwnerNetwork runs a git network call the owner started (fetch,
// ls-remote, push; args without git's -c prefix) with ownerNetworkArgs and
// ownerNetworkEnv, in its own process group killed whole when ctx ends. It
// is the one place the rule for an owner's network write lives (coach
// repository PRs, spec 4.2): no prompt of any kind, the owner's credentials
// through gh for https and the ssh agent in batch mode for ssh.
func ExecOwnerNetwork(ctx context.Context, dir, ghPath, name string, args ...string) (stdout, stderr []byte, err error) {
	return run(ctx, dir, ownerNetworkEnv, nil, true, name, ownerNetworkArgs(ghPath, args...)...)
}

// ExecOwnerPush runs a git push as the owner's own from a terminal: the
// repository's hooks run (OwnerArgs) and the configured credential helpers
// stay, and ssh is the owner's (ownerSSH). Unlike a terminal's it never
// prompts (ownerNetworkEnv), and it has its own process group, killed whole
// when ctx ends, the hook's children included.
func ExecOwnerPush(ctx context.Context, dir, name string, args ...string) (stdout, stderr []byte, err error) {
	ssh, stderr, err := ownerSSH(ctx, dir, name)
	if err != nil {
		return nil, stderr, err
	}
	env := append(slices.Clone(ownerNetworkEnv), ssh...) // the last of a name counts
	return run(ctx, dir, env, nil, true, name, OwnerArgs(args...)...)
}

// ExecEnv is Exec with extraEnv appended after the inherited repository
// variables are dropped: a caller's own GIT_INDEX_FILE (the reviewer's
// temporary index) reaches git, an inherited one never does.
func ExecEnv(ctx context.Context, dir string, extraEnv []string, stdin []byte, name string, args ...string) (stdout, stderr []byte, err error) {
	return run(ctx, dir, extraEnv, stdin, false, name, args...)
}

// NoLazyFetchEnv is the extraEnv of a read of blobs that must not reach the
// network: in a partial clone git would fetch a missing one from origin, and
// fails instead. The empty protocol list is for a git older than the variable.
func NoLazyFetchEnv() []string { return []string{"GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL="} }

// ExecTo is ExecEnv without stdin whose stdout goes to w as it comes, for an
// output of no known size. When w fails, the rest is not read and err is w's
// error, or that of the process that could write no further.
func ExecTo(ctx context.Context, dir string, extraEnv []string, w io.Writer, name string, args ...string) (stderr []byte, err error) {
	c, sweep := command(ctx, dir, extraEnv, false, name, args...)
	defer sweep()
	var errOut bytes.Buffer
	c.Stdout, c.Stderr = w, &errOut
	err = c.Run()
	return bytes.TrimSpace(errOut.Bytes()), err
}

// groupKey marks a context under which every process runs in its own
// process group (WithProcessGroup).
type groupKey struct{}

// WithProcessGroup is ctx under which every process this package starts runs
// in its own process group: when ctx ends the whole group is killed — the
// children git starts included — and then waited for (WaitDelay). A
// long-lived caller with its own deadline per call (the Go hub's git
// refresher) uses it so a timed-out read leaves nothing behind.
func WithProcessGroup(ctx context.Context) context.Context {
	return context.WithValue(ctx, groupKey{}, true)
}

// gracefulKey carries the grace of WithGracefulStop.
type gracefulKey struct{}

// WithGracefulStop is WithProcessGroup, but when ctx ends the group is asked
// first (SIGTERM: git then removes its lock files), and what is left of it
// after grace is killed. The call returns when the whole group is gone, also
// if the process itself ended first: a hook's own git has locks too. For a git that
// writes where a lock left behind would stop the owner's own git. grace is
// also how long a process that a finished git left behind may hold its output
// (exec.ErrWaitDelay).
func WithGracefulStop(ctx context.Context, grace time.Duration) context.Context {
	return context.WithValue(ctx, gracefulKey{}, grace)
}

// outputFilesKey marks a context of WithOutputFiles.
type outputFilesKey struct{}

// WithOutputFiles is ctx under which git's output, and what it reads, go
// through files and not through pipes. A pipe ends only when every process that
// has it open is gone: one that git left behind, or a fork of this process that
// has not reached its exec. If that takes longer than WaitDelay, a git that did
// its work returns exec.ErrWaitDelay, with an output that may be cut short.
// With files the output is whole when git ends. For a caller that has to tell a
// failed git from a computer that was busy.
func WithOutputFiles(ctx context.Context) context.Context {
	return context.WithValue(ctx, outputFilesKey{}, true)
}

// run is ExecEnv; group (or a WithProcessGroup ctx) puts the process in its
// own process group, killed whole when ctx ends; so does WithGracefulStop,
// with its warning first.
func run(ctx context.Context, dir string, extraEnv []string, stdin []byte, group bool, name string, args ...string) (stdout, stderr []byte, err error) {
	c, sweep := command(ctx, dir, extraEnv, group, name, args...)
	defer sweep()
	if ctx.Value(outputFilesKey{}) != nil {
		return runWithFiles(c, stdin)
	}
	if stdin != nil {
		c.Stdin = bytes.NewReader(stdin)
	}
	var out, errOut bytes.Buffer
	c.Stdout, c.Stderr = &out, &errOut
	err = c.Run()
	return out.Bytes(), bytes.TrimSpace(errOut.Bytes()), err
}

// command is run's process before its input and output are set. sweep is to
// be called once it has run.
func command(ctx context.Context, dir string, extraEnv []string, group bool, name string, args ...string) (c *exec.Cmd, sweep func()) {
	c = exec.CommandContext(ctx, name, args...)
	c.WaitDelay = time.Second
	sweep = func() {}
	if grace, ok := ctx.Value(gracefulKey{}).(time.Duration); ok {
		sweep = stopGracefully(c, grace)
	} else if group || ctx.Value(groupKey{}) != nil {
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	}
	c.Dir = dir
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		return slices.Contains(repositoryEnv, key)
	})
	env = append(env, "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_EDITOR=true", "GH_PROMPT_DISABLED=1", "LC_ALL=C")
	c.Env = append(env, extraEnv...)
	return c, sweep
}

// runWithFiles is c's run under WithOutputFiles.
func runWithFiles(c *exec.Cmd, stdin []byte) (stdout, stderr []byte, err error) {
	var files [3]*os.File // stdin, stdout, stderr
	for i := range files {
		if i == 0 && stdin == nil {
			continue
		}
		if files[i], err = unnamedFile(); err != nil {
			return nil, nil, err
		}
		defer files[i].Close()
	}
	if stdin != nil {
		if _, err := files[0].WriteAt(stdin, 0); err != nil {
			return nil, nil, err
		}
		c.Stdin = files[0]
	}
	c.Stdout, c.Stderr = files[1], files[2]
	runErr := c.Run()
	if stdout, err = writtenTo(files[1]); err == nil {
		stderr, err = writtenTo(files[2])
	}
	if runErr != nil {
		err = runErr
	}
	return stdout, bytes.TrimSpace(stderr), err
}

// unnamedFile is a temporary file that is gone once nobody has it open.
func unnamedFile() (*os.File, error) {
	f, err := os.CreateTemp("", "watchtower-git-*")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(f.Name()); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// writtenTo is what f holds now. It leaves f's offset alone: a process that
// git left behind shares it.
func writtenTo(f *os.File) ([]byte, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return io.ReadAll(io.NewSectionReader(f, 0, info.Size()))
}

// groupPoll is how often a stopped group is looked at: no event tells that a
// process group is gone.
const groupPoll = 10 * time.Millisecond

// stopGracefully sets c up for WithGracefulStop. sweep, called once c has
// run, gives a cut-off run's group what is left of grace to end, and kills
// what is there then; the end of WaitDelay killed only c itself.
func stopGracefully(c *exec.Cmd, grace time.Duration) (sweep func()) {
	var asked time.Time // written before Run returns; zero: not cut off
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.WaitDelay = grace
	c.Cancel = func() error {
		asked = time.Now()
		return syscall.Kill(-c.Process.Pid, syscall.SIGTERM)
	}
	return func() {
		if asked.IsZero() {
			return
		}
		group := -c.Process.Pid
		for syscall.Kill(group, 0) == nil { // an error: nothing there to signal
			left := grace - time.Since(asked)
			if left <= 0 {
				_ = syscall.Kill(group, syscall.SIGKILL)
				return
			}
			time.Sleep(min(left, groupPoll))
		}
	}
}
