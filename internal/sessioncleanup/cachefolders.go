package sessioncleanup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// Cache folders of a workbench (#2987, spec §3.2): the kinds of
// regenerable output Watchtower knows per ecosystem (cacheKinds), the
// checks a folder the owner or an agent adds must pass, and the detection
// the settings screen shows. Every text the owner and the agent see about
// a cache folder is here, so the CLI, the MCP tool and the Desktop show
// the same words.

// CacheKind is one kind of cache folder: the folder name, its label on the
// settings screen, and the tracked files that detect it in a project.
// ByContent: the folder is recognised by what it holds, under any name
// (Xcode's DerivedData), not by its name beside a marker.
type CacheKind struct {
	Name, Label string
	Markers     []string
	ByContent   bool
	// proof is how the prune proves a folder of this name is the kind's.
	proof cacheProof
	// files must be regular files and dirs real directories inside a
	// proofContent folder.
	files, dirs []string
	// managed are the folders (relative to the cache folder) whose every
	// child is the tool's own git clone or mirror of a package — SwiftPM's
	// checkouts (a clone, with its submodules' gitfiles) and repositories
	// (bare mirrors). SwiftPM resets them on the next resolve, and an
	// edited package lives in Packages/ (`swift package edit`), outside the
	// build folder, so they are build output. A `.git` anywhere else in the
	// folder keeps it (holdsForeignGit).
	managed []string
}

// cacheProof is how a folder of a kind's name is proven to be that kind.
type cacheProof int

const (
	// proofSibling: one of the kind's markers is a regular file in the
	// folder's parent (package.json beside node_modules).
	proofSibling cacheProof = iota
	// proofContent: the folder holds its tool's own files (files, dirs:
	// .build's workspace-state.json, DerivedData's info.plist and Build).
	proofContent
	// proofAdded: the folder is at a path the workbench added (addedKind);
	// no proof of its own, its path is the declaration.
	proofAdded
)

// cacheKinds is the one table of cache kinds, in display order (spec §3.2).
// dist and out are not kinds (D15): they are often committed or hand-made
// release output, and no marker tells a cache apart; a project adds them
// by hand.
var cacheKinds = []CacheKind{
	{Name: ".build", Label: "Swift package", Markers: []string{"Package.swift"}, proof: proofContent,
		files: []string{"workspace-state.json"}, managed: []string{"checkouts", "repositories"}},
	derivedDataKind,
	{Name: "node_modules", Label: "Node", Markers: []string{"package.json"}},
	{Name: "target", Label: "Rust or Maven", Markers: []string{"Cargo.toml", "pom.xml"}},
	{Name: ".next", Label: "Next.js", Markers: []string{"next.config.js", "next.config.mjs", "next.config.ts"}},
	{Name: ".venv", Label: "Python", Markers: []string{"pyproject.toml", "requirements.txt"}},
	{Name: ".pytest_cache", Label: "Python", Markers: []string{"pyproject.toml", "requirements.txt"}},
	{Name: ".gradle", Label: "Gradle", Markers: gradleMarkers},
	{Name: "build", Label: "Gradle", Markers: gradleMarkers},
}

var gradleMarkers = []string{"settings.gradle", "settings.gradle.kts", "build.gradle", "build.gradle.kts"}

// derivedDataKind is Xcode's DerivedData (its info.plist and Build). A
// folder of another name a build was pointed at (-derivedDataPath .derived,
// .build-mobile-dd, …) is one by its content (derivedDataByContent, #2402
// §4), at the worktree's root or one level below (derivedDataDepth).
var derivedDataKind = CacheKind{Name: "DerivedData", Label: "Xcode build",
	Markers: []string{"Package.swift", "*.xcodeproj", "project.yml"}, ByContent: true, proof: proofContent,
	files: []string{"info.plist"}, dirs: []string{"Build"},
	managed: []string{filepath.Join("SourcePackages", "checkouts"), filepath.Join("SourcePackages", "repositories")}}

// addedKind is the kind of a folder found at a path the workbench added
// (spec §3.2): its trash marker says `kind: added`.
var addedKind = CacheKind{Name: "added", Label: "Added", proof: proofAdded}

// CacheKinds is the cacheKinds table, in display order; a copy the caller
// may change.
func CacheKinds() []CacheKind {
	out := slices.Clone(cacheKinds)
	for i := range out {
		k := &out[i]
		k.Markers, k.files, k.dirs, k.managed = slices.Clone(k.Markers), slices.Clone(k.files),
			slices.Clone(k.dirs), slices.Clone(k.managed)
	}
	return out
}

// guardsProtected: a folder of this kind is no cache while a protected
// name (protectedName) is inside it — an added folder and the kinds that
// came with the cache set (target, .next, .venv, …). The silent built-ins
// W9 skips (.build, node_modules, DerivedData) keep their behaviour from
// before the set (controller ruling 1): no walk for them.
func (k CacheKind) guardsProtected() bool {
	return k.proof == proofAdded || !regenerableCaches[k.Name] && k.Name != derivedDataKind.Name
}

// cacheKindNamed is the kind called name.
func cacheKindNamed(name string) (CacheKind, bool) {
	i := slices.IndexFunc(cacheKinds, func(k CacheKind) bool { return k.Name == name })
	if i < 0 {
		return CacheKind{}, false
	}
	return cacheKinds[i], true
}

// IsCacheKind reports whether the settings path name is a detected kind's
// name in any ASCII case: the cache folder rows compare their path COLLATE
// NOCASE, so a "Node_Modules" row would shadow the owner's node_modules
// switch. Only settings paths fold; a folder on disk is its kind by its
// exact name (cacheKindNamed), as the owner's on/off map is keyed.
func IsCacheKind(name string) bool {
	return slices.ContainsFunc(cacheKinds, func(k CacheKind) bool { return SameCacheFolderPath(k.Name, name) })
}

// SameCacheFolderPath compares two cache folder paths as the rows' COLLATE
// NOCASE column does: ASCII letters fold, nothing else ("caché" and "CACHÉ"
// are two paths).
func SameCacheFolderPath(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// cacheKindProven: the folder named name in dir is a real directory (no
// symlink), holds no .git entry (a repository of that name is never a
// cache), and is its kind's by the kind's proof — a marker beside it, or
// its tool's own files inside (buildDirKind, the prune's lenient reading).
// A DerivedData of another name is found by its content where the prune
// walks (derivedDataByContent), not here. Any lookup that fails is "not
// proven".
func cacheKindProven(dir, name string) (CacheKind, bool) {
	if _, known := cacheKindNamed(name); !known {
		return CacheKind{}, false
	}
	folder := filepath.Join(dir, name)
	if fi, err := os.Lstat(folder); err != nil || !fi.IsDir() {
		return CacheKind{}, false
	}
	k, ok, _ := buildDirKind(CacheSet{}, folder, name, false)
	return k, ok
}

// CacheSet is the cache folders of a workbench, resolved (spec §3.2): every
// kind of cacheKinds and the silent built-ins, less the kinds switched off,
// plus the paths added (but for one whose last element is a kind switched
// off: the off wins, isAdded). The zero value is the default set: every kind on,
// nothing added — a workbench with no settings row.
type CacheSet struct {
	off   map[string]bool // kind names switched off
	added []string        // cleaned paths from the worktree root, with `/`
}

// cacheSetOf is the cache set of one workbench's settings, or of several
// under the union rule (D12): a kind is off only when every one switched it
// off; a path is added when any one lists it. An off row of a name that is
// no kind, and an added row CleanCacheFolderPath refuses (written before a
// rule tightened), count for nothing — the latter fails closed: the folder
// is work, not a cache.
func cacheSetOf(settings ...db.WorktreeCleanupSettings) CacheSet {
	var cs CacheSet
	offCount := map[string]int{}
	for _, s := range settings {
		seen := map[string]bool{}
		for _, r := range s.Rows {
			switch r.State {
			case db.CacheFolderOff:
				if _, ok := cacheKindNamed(r.Path); ok && !seen[r.Path] {
					seen[r.Path] = true
					offCount[r.Path]++
				}
			case db.CacheFolderAdded:
				if p, refusal := CleanCacheFolderPath(r.Path); refusal == nil && !slices.Contains(cs.added, p) {
					cs.added = append(cs.added, p)
				}
			}
		}
	}
	for name, n := range offCount {
		if n == len(settings) {
			if cs.off == nil {
				cs.off = map[string]bool{}
			}
			cs.off[name] = true
		}
	}
	slices.Sort(cs.added)
	return cs
}

// kindOn: the kind called name is not switched off.
func (cs CacheSet) kindOn(name string) bool { return !cs.off[name] }

// isAdded: rel (from the worktree root, with `/`) is an added path, matched
// exactly, whose last element is no kind the set switches off (spec §3: the
// owner's off wins over any added row; the name matches exactly, as
// kindOn's does). Such a folder is work, like any folder of an off kind.
func (cs CacheSet) isAdded(rel string) bool {
	return slices.Contains(cs.added, rel) && cs.kindOn(path.Base(rel))
}

// Refusal codes of an added cache folder (spec §8.1).
const (
	RefusalEmpty           = "empty"
	RefusalAbsolute        = "absolute"
	RefusalOutside         = "outside"
	RefusalProtected       = "protected"
	RefusalAlreadyDetected = "already_detected"
	RefusalTracked         = "tracked"
	RefusalNotIgnored      = "not_ignored"
	RefusalNoRepository    = "no_repository"
	RefusalCheckFailed     = "check_failed"
	RefusalTrashName       = "trash_name"
)

// Refusal texts (spec §8.1, §4.4). A placeholder is written bare, without
// backticks: the CLI, the MCP tool and the Desktop show the same text.
const (
	textEmpty           = "Give a folder inside the worktree, like .cache."
	textAbsolute        = "Give a folder inside the worktree, like .cache — not an absolute path."
	textOutside         = "A cache folder stays inside the worktree: “..” is not allowed."
	textProtected       = "%s is never a cache: it can hold unsaved work."
	textAlreadyDetected = "%s is already a detected cache folder."
	textTracked         = "git tracks files in %s. Only folders git ignores can be caches."
	textNotIgnored      = "git does not ignore %s. Only folders git ignores can be caches."
	textNoRepository    = "None of this workbench's folders is a git repository, so nothing can be a cache."
	textCheckFailed     = "git could not be asked whether %s is ignored: %v. Nothing was saved."
	textOwnerRowRemove  = "%s was added by the owner; only the owner removes it, in Project setup"
	textTrashName       = "%s cannot be a cache folder: its name has “*” or “" + trashInfix + "” in it."

	// DetectedRemoveRefusal is the agent's refusal to remove a detected
	// kind (spec §4.4).
	DetectedRemoveRefusal = "detected folders can only be switched off by the owner, in Project setup"
)

// OwnerRowRemoveRefusal is the agent's refusal to remove the row the owner
// added at path (spec §4.4).
func OwnerRowRemoveRefusal(path string) string { return fmt.Sprintf(textOwnerRowRemove, path) }

// CacheFolderRefusal is why a folder cannot be added as a cache: one of the
// Refusal codes and its text, shown verbatim.
type CacheFolderRefusal struct {
	Code, Message string
}

func refuse(code, message string) *CacheFolderRefusal {
	return &CacheFolderRefusal{Code: code, Message: message}
}

// protectedName: a folder of this name can hold unsaved work and is never a
// cache, nor inside one (D3). Compared case-insensitively: on a
// case-insensitive volume `.Claude` and `.ENV.local` are the same folders.
func protectedName(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case ".git", ".superpowers", ".watchtower", ".claude", ".codex":
		return true
	}
	return strings.HasPrefix(name, ".env") || agentSettingsDir(name)
}

// agentSettingsDir: name (lower case) is a registered session agent's
// per-folder settings directory.
func agentSettingsDir(name string) bool {
	for _, h := range harness.With[harness.Presenter]() {
		p, ok := harness.As[harness.Presenter](h)
		if !ok {
			continue
		}
		if s := p.Presentation().Session; s != nil && slices.Contains(s.SettingsDirs, name) {
			return true
		}
	}
	return false
}

// CleanCacheFolderPath is raw as an added cache folder: a path from the
// worktree root, cleaned, with `/` (`./.cache/` is `.cache`), or the
// refusal of an empty, absolute or outside path, a protected element
// (named in the text), a detected kind's name, or a last element the prune
// could not move aside and find again (trashableName). It reads no file.
func CleanCacheFolderPath(raw string) (string, *CacheFolderRefusal) {
	raw = strings.TrimSpace(raw)
	switch {
	case raw == "":
		return "", refuse(RefusalEmpty, textEmpty)
	case strings.HasPrefix(raw, "/"):
		return "", refuse(RefusalAbsolute, textAbsolute)
	case slices.Contains(strings.Split(raw, "/"), ".."):
		return "", refuse(RefusalOutside, textOutside)
	}
	p := path.Clean(raw)
	if p == "." {
		return "", refuse(RefusalEmpty, textEmpty)
	}
	for _, el := range strings.Split(p, "/") {
		if protectedName(el) {
			return "", refuse(RefusalProtected, fmt.Sprintf(textProtected, el))
		}
	}
	if IsCacheKind(p) {
		return "", refuse(RefusalAlreadyDetected, fmt.Sprintf(textAlreadyDetected, p))
	}
	if !trashableName(path.Base(p)) {
		return "", refuse(RefusalTrashName, fmt.Sprintf(textTrashName, p))
	}
	return p, nil
}

// CheckCacheFolderAdd is nil when raw may be added to a workbench whose
// folders are folders, else its refusal (spec §3.2): the path checks of
// CleanCacheFolderPath, then git in every folder that is a git repository,
// from its checkout's root — at least one must ignore `./<path>/`
// (check-ignore; the `./` keeps a leading `:` from reading as pathspec
// magic) and none may track a file in it under any case spelling
// (ls-files --cached, icase and literal).
// Tracked wins over not ignored. A folder that is not a repository is
// skipped; none at all is no_repository. Any git failure is check_failed
// (fail closed): nothing may be saved on a check that did not run.
func CheckCacheFolderAdd(ctx context.Context, git GitRunner, folders []string, raw string) *CacheFolderRefusal {
	p, r := CleanCacheFolderPath(raw)
	if r != nil {
		return r
	}
	failed := func(err error) *CacheFolderRefusal {
		return refuse(RefusalCheckFailed, fmt.Sprintf(textCheckFailed, p, err))
	}
	bin, ok := git.GitBinary()
	if !ok {
		return failed(ErrNoGit)
	}
	g := gitCmd{run: git, bin: bin}
	repos, ignored, tracked := 0, false, false
	for _, folder := range folders {
		in, err := inGitRepository(folder)
		if err != nil {
			return failed(err)
		}
		if !in {
			continue
		}
		repos++
		out, err := g.output(ctx, folder, "rev-parse", "--show-toplevel")
		if err != nil {
			return failed(err)
		}
		// Only git's newline goes: a checkout root may end in a space.
		top := strings.TrimSuffix(string(out), "\n")
		// Any spelling of p: on a case-insensitive volume the index's
		// Generated/ is the folder named generated.
		out, err = g.output(ctx, top, "ls-files", "-z", "--cached", "--", ":(icase,literal)"+p)
		if err != nil {
			return failed(err)
		}
		tracked = tracked || len(out) > 0
		_, code, err := g.exitCode(ctx, top, "check-ignore", "-q", "--", "./"+p+"/")
		if err != nil {
			return failed(err)
		}
		ignored = ignored || code == 0
	}
	switch {
	case repos == 0:
		return refuse(RefusalNoRepository, textNoRepository)
	case tracked:
		return refuse(RefusalTracked, fmt.Sprintf(textTracked, p))
	case !ignored:
		return refuse(RefusalNotIgnored, fmt.Sprintf(textNotIgnored, p))
	}
	return nil
}

// inGitRepository: folder exists and it or a parent holds a .git entry, so
// git works in it. A missing folder is not one; a lookup that fails
// otherwise is an error.
func inGitRepository(folder string) (bool, error) {
	if _, err := os.Stat(folder); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err //nolint:wrapcheck // the path is in the error
	}
	for dir := filepath.Clean(folder); ; {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return true, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false, err //nolint:wrapcheck // the path is in the error
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false, nil
		}
		dir = parent
	}
}

// dirMarker: the marker is a directory (Xcode's *.xcodeproj), detected by
// the files git tracks under it; every other marker is a file.
func dirMarker(m string) bool { return strings.HasSuffix(m, ".xcodeproj") }

// DetectedKind is a cache kind found in a folder, and the first of its
// markers git tracks there.
type DetectedKind struct {
	Name, Marker string
}

// DetectCacheKinds is the cache kinds whose markers git tracks in folder at
// any depth (`git ls-files -z -- ':(glob)**/<marker>'`, a marker that is a
// directory such as *.xcodeproj by the files under it), in display order.
// Ignored trees are not listed, so a package.json inside node_modules
// detects nothing. A folder that is not a git repository detects nothing.
// The screen shows it; the engine never reads it.
func DetectCacheKinds(ctx context.Context, git GitRunner, folder string) ([]DetectedKind, error) {
	in, err := inGitRepository(folder)
	if err != nil || !in {
		return nil, err
	}
	bin, ok := git.GitBinary()
	if !ok {
		return nil, ErrNoGit
	}
	g := gitCmd{run: git, bin: bin}
	tracked := map[string]bool{}
	var out []DetectedKind
	for _, k := range cacheKinds {
		for _, m := range k.Markers {
			has, seen := tracked[m]
			if !seen {
				specs := []string{":(glob)**/" + m}
				if dirMarker(m) {
					specs = append(specs, ":(glob)**/"+m+"/**")
				}
				list, err := g.output(ctx, folder, append([]string{"ls-files", "-z", "--"}, specs...)...)
				if err != nil {
					return nil, fmt.Errorf("detect cache folders in %s: %w", folder, err)
				}
				has = len(bytes.TrimRight(list, "\x00")) > 0
				tracked[m] = has
			}
			if has {
				out = append(out, DetectedKind{Name: k.Name, Marker: m})
				break
			}
		}
	}
	return out, nil
}
