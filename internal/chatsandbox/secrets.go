// Package chatsandbox holds what a chat child may never touch: the secret
// paths the chat permission gate refuses and the sandbox profile denies,
// and the macOS-protected folders the gate must not even stat (spec
// 2026-12-03-chat-workbench-parity §2). It imports nothing of
// internal/chat, so the gate's policy and the sandbox can both read it.
package chatsandbox

import (
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
)

// SecretKind says who refuses a secret path.
type SecretKind int

const (
	// SandboxDenied: no process of the chat's chain needs it; the sandbox
	// profile denies it to every tool and every child, card or not.
	SandboxDenied SecretKind = iota + 1
	// GateDenied: the chain itself reads it (the watchtower MCP server, the
	// CLI's login), so the sandbox allows it; the gate refuses every file
	// tool naming it and offers no Allow always on a command naming it.
	GateDenied
)

func (k SecretKind) String() string {
	switch k {
	case SandboxDenied:
		return "sandbox"
	case GateDenied:
		return "gate"
	default:
		return "none"
	}
}

// SecretPath is one secret file or folder, absolute.
type SecretPath struct {
	Path string
	Kind SecretKind
}

// secretSpecs are the two lists of spec §2, relative to a home. The data
// folder's exception (the chat's own chat-work/<id>) is the gate's to make:
// only it knows the chat.
var secretSpecs = []struct {
	rel  string
	kind SecretKind
}{
	{".ssh", SandboxDenied},
	{".aws", SandboxDenied},
	{".gnupg", SandboxDenied},
	{".netrc", SandboxDenied},
	{".config/gh", SandboxDenied},
	{".docker/config.json", SandboxDenied},
	{".kube", SandboxDenied},
	{".config/watchtower", GateDenied},
	{".local/share/watchtower", GateDenied},
	{"Library/Application Support/Watchtower", GateDenied},
	{".claude/.credentials.json", GateDenied},
	{".claude.json", GateDenied},
	{".codex/auth.json", GateDenied},
	{"Library/Keychains", GateDenied},
}

// secretNeedles are spellings of the secret paths a command line can carry
// where its words cannot be resolved ($VAR/…, a quoted glob): any of them in
// the text, case folded, marks it. A false mark only costs a card.
var secretNeedles = []string{
	".ssh", ".aws", ".gnupg", ".netrc", ".config/gh", ".docker/config.json",
	".kube", ".config/watchtower", ".local/share/watchtower",
	"application support/watchtower", ".credentials.json", ".claude.json",
	".codex/auth.json", "library/keychains",
}

// ProtectedHomeDirs are the places under a home that macOS guards with TCC
// (Desktop, Documents, Downloads, iCloud Drive, other apps' containers,
// Photos, Mail…). A stat there from a process Watchtower started can raise
// a privacy prompt in Watchtower's name, so the gate decides on them
// lexically and never touches them. The same list as internal/chat's
// protectedHomeDirs (pinned equal by TestProtectedDirs_MatchChatsandbox).
var ProtectedHomeDirs = []string{
	"Desktop", "Documents", "Downloads", "Pictures", "Movies", "Music", ".Trash",
	"Library/Mobile Documents", "Library/CloudStorage",
	"Library/Containers", "Library/Group Containers", "Library/Daemon Containers",
	"Library/Application Support/AddressBook", "Library/Application Support/CallHistoryDB",
	"Library/Application Support/CallHistoryTransactions", "Library/Application Support/com.apple.TCC",
	"Library/Application Support/FileProvider", "Library/Application Support/Knowledge",
	"Library/Calendars", "Library/Reminders", "Library/Mail", "Library/Messages", "Library/Safari",
	"Library/Cookies", "Library/HomeKit", "Library/Photos", "Library/Biome", "Library/Suggestions",
	"Library/IdentityServices", "Library/Accounts", "Library/PersonalizationPortrait",
	"Library/Metadata/CoreSpotlight", "Library/Application Support/MobileSync",
}

// ProtectedRoots are the mount points of removable and network volumes
// (TCC-guarded), outside any home; internal/chat's protectedRoots.
var ProtectedRoots = []string{"/Volumes", "/Network", "/home", "/net"}

// firmlinkData is where macOS's data volume shows the firmlinked folders:
// /System/Volumes/Data/Users is /Users.
const firmlinkData = "/System/Volumes/Data"

// Errors of Walk.
var (
	// ErrProtected: the path, or a symlink hop on the way, lies in a
	// TCC-guarded folder; nothing there was touched.
	ErrProtected = errors.New("path is in a macOS-protected folder")
	// ErrDangling: a symlink on the way points at something missing; where
	// a write would land cannot be known.
	ErrDangling = errors.New("path goes through a symlink to a missing target")
	// ErrLoop: too many symlink hops.
	ErrLoop = errors.New("too many symlinks")
)

// SecretPaths are the secret paths expanded against the account's homes.
var SecretPaths = ExpandSecrets(AccountHomes())

// AccountHomes are the home from $HOME and the account's own: they differ
// when HOME is overridden (internal/chat's accountHomes, mirrored here so
// this package needs nothing of internal/chat).
func AccountHomes() []string {
	var homes []string
	if h, err := os.UserHomeDir(); err == nil {
		homes = append(homes, h)
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" && !slices.Contains(homes, u.HomeDir) {
		homes = append(homes, u.HomeDir)
	}
	return homes
}

// ExpandSecrets is the secret list for homes: every relative entry under
// every absolute home and under its symlink-resolved spelling, plus each
// entry's own resolved spelling when that differs (~/.config linked into a
// dotfiles repository). Matching is then lexical.
func ExpandSecrets(homes []string) []SecretPath {
	var out []SecretPath
	seen := map[string]bool{}
	add := func(p string, kind SecretKind) {
		if !seen[p] {
			seen[p] = true
			out = append(out, SecretPath{Path: p, Kind: kind})
		}
	}
	for _, h := range homes {
		if !filepath.IsAbs(h) {
			continue
		}
		spellings := []string{filepath.Clean(h)}
		if r := Resolve(h, homes); r != spellings[0] {
			spellings = append(spellings, r)
		}
		for _, home := range spellings {
			for _, s := range secretSpecs {
				p := filepath.Join(home, s.rel)
				add(p, s.kind)
				add(Resolve(p, homes), s.kind)
			}
		}
	}
	return out
}

// IsSecret reports whether path names a secret path of this account or
// lies inside one. "~" and "~/" expand to $HOME; the path is checked as
// written (cleaned) and as walked through its symlinks. A relative path
// cannot be placed, so only its spelling is checked (MentionsSecret):
// callers resolve against the chat's folder first.
func IsSecret(path string) (SecretKind, bool) {
	home, _ := os.UserHomeDir()
	p := ExpandHome(path, home)
	if !filepath.IsAbs(p) {
		if MentionsSecret(filepath.Clean(p)) {
			return GateDenied, true
		}
		return 0, false
	}
	if k, ok := MatchSecret(SecretPaths, p); ok {
		return k, true
	}
	if r, err := Walk(p, AccountHomes()); err == nil {
		return MatchSecret(SecretPaths, r)
	}
	return 0, false
}

// MatchSecret reports whether the absolute path, as spelled (cleaned, the
// firmlink spelling folded), is a secret of list or inside one, case
// folded. It touches no file: callers pass each spelling they hold.
func MatchSecret(list []SecretPath, path string) (SecretKind, bool) {
	if !filepath.IsAbs(path) {
		return 0, false
	}
	p := Lexical(path)
	for _, s := range list {
		if Within(p, s.Path, true) {
			return s.Kind, true
		}
	}
	return 0, false
}

// ContainsSecret reports whether a secret path lies inside dir (dir is an
// ancestor of one): a search or listing rooted there reaches it. Lexical,
// like MatchSecret.
func ContainsSecret(list []SecretPath, dir string) (SecretKind, bool) {
	if !filepath.IsAbs(dir) {
		return 0, false
	}
	d := Lexical(dir)
	for _, s := range list {
		if Within(s.Path, d, true) {
			return s.Kind, true
		}
	}
	return 0, false
}

// MentionsSecret reports whether text carries a secret path's spelling,
// case folded (APFS is case-insensitive).
func MentionsSecret(text string) bool {
	lower := strings.ToLower(text)
	for _, n := range secretNeedles {
		if strings.Contains(lower, n) {
			return true
		}
	}
	return false
}

// ExpandHome turns "~" and a leading "~/" into home by replacing the
// prefix only: the rest is not cleaned, so a ".." after a symlink is still
// walked physically. Any other path, "~user" included, is returned as is.
func ExpandHome(path, home string) string {
	if home == "" {
		return path
	}
	if path == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return strings.TrimSuffix(home, "/") + "/" + rest
	}
	return path
}

// Lexical is path cleaned, with the data volume's firmlink spelling folded
// (/System/Volumes/Data/Users/x → /Users/x) without asking the disk: for
// matching that may only refuse more.
func Lexical(path string) string {
	p := filepath.Clean(path)
	if p == firmlinkData {
		return "/"
	}
	if rest, ok := strings.CutPrefix(p, firmlinkData+"/"); ok {
		return "/" + rest
	}
	return p
}

// Protected reports, lexically, whether path is in a TCC-guarded folder:
// one of ProtectedRoots or ProtectedHomeDirs under one of homes. Case
// folded, firmlink spelling folded.
func Protected(path string, homes []string) bool {
	p := Lexical(path)
	for _, r := range ProtectedRoots {
		if Within(p, r, true) {
			return true
		}
	}
	for _, h := range homes {
		if !filepath.IsAbs(h) {
			continue
		}
		for _, d := range ProtectedHomeDirs {
			if Within(p, filepath.Join(Lexical(h), d), true) {
				return true
			}
		}
	}
	return false
}

// Walk resolves an absolute path the way the system walks it, one
// component at a time: a ".." climbs from where the walk physically is, a
// symlink is read and followed. Before each component is looked at,
// Protected is checked, so nothing in a TCC-guarded folder is ever
// touched (ErrProtected). A missing tail is appended cleaned (a write
// creates it), but a missing component a symlink's target named is
// ErrDangling. The data volume's firmlink spelling is folded when the disk
// confirms both name the same folder. A relative path is only cleaned.
func Walk(path string, homes []string) (string, error) {
	if !filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	if Protected(path, homes) {
		return "", ErrProtected
	}
	type comp struct {
		name     string
		fromLink bool
	}
	split := func(p string, fromLink bool) []comp {
		var out []comp
		for _, n := range strings.Split(p, "/") {
			out = append(out, comp{n, fromLink})
		}
		return out
	}
	queue := split(path, false)
	cur := "/"
	hops := 0
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		switch c.name {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, c.name)
		if Protected(next, homes) {
			return "", ErrProtected
		}
		info, err := os.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) {
			rest := []string{next}
			for _, q := range queue {
				if q.fromLink {
					c.fromLink = true
				}
				rest = append(rest, q.name)
			}
			if c.fromLink {
				return "", ErrDangling
			}
			return foldFirmlink(filepath.Join(rest...), homes), nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			cur = next
			continue
		}
		if hops++; hops > 40 {
			return "", ErrLoop
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(target) {
			cur = "/"
		}
		queue = append(split(target, true), queue...)
	}
	return foldFirmlink(cur, homes), nil
}

// foldFirmlink maps a /System/Volumes/Data/X spelling to /X when the
// longest existing prefix of each is the same file.
func foldFirmlink(p string, homes []string) string {
	alt := Lexical(p)
	if alt == p {
		return p
	}
	for e, a := p, alt; e != firmlinkData && e != "/"; e, a = filepath.Dir(e), filepath.Dir(a) {
		if Protected(a, homes) {
			return p
		}
		ei, err := os.Stat(e)
		if err != nil {
			continue
		}
		if ai, err := os.Stat(a); err == nil && os.SameFile(ei, ai) {
			return alt
		}
		return p
	}
	return p
}

// Resolve is Walk with the spelling as written (cleaned) on any error: for
// trusted folders (a chat's cwd, a home), never for a decision about a
// model's path.
func Resolve(path string, homes []string) string {
	if r, err := Walk(path, homes); err == nil {
		return r
	}
	return filepath.Clean(path)
}

// Within reports whether path is dir or lies inside it. foldCase compares
// case-insensitively (for secrets and protected folders: a wider match only
// refuses more).
func Within(path, dir string, foldCase bool) bool {
	if foldCase {
		path, dir = strings.ToLower(path), strings.ToLower(dir)
	}
	if path == dir || dir == "/" {
		return true
	}
	return strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}
