// Package chatsandbox holds what a chat child may never touch: the secret
// paths the chat permission gate refuses and the sandbox profile denies
// (spec 2026-12-03-chat-workbench-parity §2). It imports nothing of
// internal/chat, so the gate's policy and the sandbox can both read it.
package chatsandbox

import (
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
// every absolute home, and under its symlink-resolved spelling when that
// differs.
func ExpandSecrets(homes []string) []SecretPath {
	var out []SecretPath
	seen := map[string]bool{}
	for _, h := range homes {
		if !filepath.IsAbs(h) {
			continue
		}
		spellings := []string{filepath.Clean(h)}
		if r := Resolve(h); r != spellings[0] {
			spellings = append(spellings, r)
		}
		for _, home := range spellings {
			for _, s := range secretSpecs {
				p := filepath.Join(home, s.rel)
				if !seen[p] {
					seen[p] = true
					out = append(out, SecretPath{Path: p, Kind: s.kind})
				}
			}
		}
	}
	return out
}

// IsSecret reports whether path names a secret path of this account or
// lies inside one. "~" and "~/" expand to $HOME; the path is checked both
// as cleaned and with its symlinks resolved. A relative path cannot be
// placed, so only its spelling is checked (MentionsSecret): callers resolve
// against the chat's folder first.
func IsSecret(path string) (SecretKind, bool) {
	home, _ := os.UserHomeDir()
	return MatchSecret(SecretPaths, ExpandHome(path, home))
}

// MatchSecret is IsSecret against an explicit list, for a path already
// expanded.
func MatchSecret(list []SecretPath, path string) (SecretKind, bool) {
	if path == "" {
		return 0, false
	}
	if !filepath.IsAbs(path) {
		if MentionsSecret(filepath.Clean(path)) {
			return GateDenied, true
		}
		return 0, false
	}
	for _, s := range list {
		for _, sp := range spellings(s.Path) {
			for _, p := range spellings(path) {
				if Within(p, sp, true) {
					return s.Kind, true
				}
			}
		}
	}
	return 0, false
}

// ContainsSecret reports whether a secret path lies inside dir (dir is an
// ancestor of one): a search or listing rooted there reaches it.
func ContainsSecret(list []SecretPath, dir string) (SecretKind, bool) {
	if !filepath.IsAbs(dir) {
		return 0, false
	}
	for _, s := range list {
		for _, sp := range spellings(s.Path) {
			for _, d := range spellings(dir) {
				if Within(sp, d, true) {
					return s.Kind, true
				}
			}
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

// ExpandHome turns "~" and a leading "~/" into home; any other path is
// returned as is ("~user" is not expanded).
func ExpandHome(path, home string) string {
	if home == "" {
		return path
	}
	if path == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return path
}

// Resolve resolves the symlinks of an absolute path the way the system
// walks it: the longest prefix that exists goes through
// filepath.EvalSymlinks (which reads ".." after a link physically), the
// part that does not exist yet is appended cleaned. A relative path is
// only cleaned.
func Resolve(path string) string {
	if !filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	parts := strings.Split(path, "/")
	for i := len(parts); i > 0; i-- {
		prefix := strings.Join(parts[:i], "/")
		if prefix == "" {
			prefix = "/"
		}
		resolved, err := filepath.EvalSymlinks(prefix)
		if err != nil {
			continue
		}
		return filepath.Clean(filepath.Join(append([]string{resolved}, parts[i:]...)...))
	}
	return filepath.Clean(path)
}

// Within reports whether path is dir or lies inside it. foldCase compares
// case-insensitively (for secrets: a wider match only refuses more).
func Within(path, dir string, foldCase bool) bool {
	if foldCase {
		path, dir = strings.ToLower(path), strings.ToLower(dir)
	}
	if path == dir || dir == "/" {
		return true
	}
	return strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// spellings are a path cleaned and with its symlinks resolved.
func spellings(p string) []string {
	clean := filepath.Clean(p)
	if r := Resolve(p); r != clean {
		return []string{clean, r}
	}
	return []string{clean}
}
