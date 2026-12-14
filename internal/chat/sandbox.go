package chat

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/chatsandbox"
)

// sandboxExecPath is macOS's sandbox-exec.
const sandboxExecPath = "/usr/bin/sandbox-exec"

// protectedHomeDirs are the standard places under a home directory that
// macOS guards with TCC (Desktop, Documents, Downloads, iCloud Drive, cloud
// storage providers, other apps' containers, Photos, Contacts, Calendars,
// Mail…), plus some Full Disk Access data. An access to one from a process
// Watchtower started can raise a privacy prompt in Watchtower's name.
var protectedHomeDirs = []string{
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

// protectedRoots are the standard mount points of removable and network
// volumes (TCC-guarded), outside any home.
var protectedRoots = []string{"/Volumes", "/Network", "/home", "/net"}

// ChildSandbox runs the claude.ai-mode child under a macOS sandbox profile
// that denies every file access — stat and existence tests included — in the
// TCC-guarded folders. The CLI touches a model-chosen path before it sends
// can_use_tool (it stats a Write target and lists its folder, and inspects
// and hashes an Artifact publish source to pin it), so the permission gate
// alone cannot keep a path in ~/Documents untouched. A sandbox denial is
// decided before TCC is consulted: the access fails with EPERM and no
// privacy prompt appears. The profile is
// inherited by everything the child starts (MCP servers included).
//
// Since #2595 every Claude chat child runs inside it (one-shot and warm),
// and the profile also denies the sandbox-denied secrets
// (chatsandbox.SecretPaths with Kind SandboxDenied: ~/.ssh, ~/.aws, …) to
// the child and everything it starts, card or not. A chat whose folder lies
// inside a protected folder (a workbench at ~/Documents/acme) gets that one
// folder back (WithCwd).
type ChildSandbox struct {
	exec  string   // sandbox-exec
	roots []string // protectedRoots, each also as its symlink-resolved spelling
	homes []string // the home directories whose protected folders are denied
	// cwds are the chat's folder, as written and symlink-resolved, when it
	// lies inside a protected folder: allowed again (WithCwd).
	cwds []string
	// secrets are the sandbox-denied secret paths, denied after everything
	// else (so not even an allowed cwd reopens one).
	secrets []string
}

// NewChildSandbox is the sandbox for this account (accountHomes). It fails
// on a system without sandbox-exec, or when the profile does not run, so the
// caller keeps claude.ai mode off instead of starting an unguarded child.
func NewChildSandbox() (*ChildSandbox, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("the file sandbox needs macOS")
	}
	return NewChildSandboxAt(sandboxExecPath, accountHomes())
}

// accountHomes are the home from $HOME and the account's own: they differ
// when HOME is overridden, and the guarded folders are the account's.
func accountHomes() []string {
	var homes []string
	if h, err := os.UserHomeDir(); err == nil {
		homes = append(homes, h)
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		homes = append(homes, u.HomeDir)
	}
	return homes
}

// NewChildSandboxAt is NewChildSandbox with an explicit sandbox-exec binary
// and home directories (tests pass a stand-in; production code calls
// NewChildSandbox). Homes are made absolute-only, symlink-resolved and
// deduplicated. It checks the profile runs by starting /usr/bin/true under
// it.
func NewChildSandboxAt(execPath string, homes []string) (*ChildSandbox, error) {
	// A denied symlink spelling does not deny its target (macOS's /home
	// is a symlink to where autofs mounts), so each root goes in both ways.
	s := &ChildSandbox{exec: execPath, roots: withResolved(protectedRoots)}
	for _, h := range homes {
		if !filepath.IsAbs(h) {
			continue
		}
		for _, spelling := range withResolved([]string{filepath.Clean(h)}) {
			for _, root := range s.roots {
				if spelling == root || strings.HasPrefix(spelling, root+"/") {
					return nil, fmt.Errorf("the file sandbox cannot cover a home on %s (%s)", root, h)
				}
			}
		}
		h = filepath.Clean(h)
		if resolved, err := filepath.EvalSymlinks(h); err == nil {
			h = resolved
		}
		if !slices.Contains(s.homes, h) {
			s.homes = append(s.homes, h)
		}
	}
	if len(s.homes) == 0 {
		return nil, errors.New("the file sandbox needs the home directory")
	}
	secrets, err := sandboxDeniedSecrets(s.homes)
	if err != nil {
		return nil, err
	}
	s.secrets = secrets
	name, args := s.command("/usr/bin/true", nil)
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("the file sandbox does not run: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return s, nil
}

// WithCwd is s for a chat whose folder is cwd: when cwd lies strictly
// inside a protected folder (a workbench at ~/Documents/acme), that folder
// alone is allowed again — the chat works there as a terminal session
// would. The rule is the gate's (chatsandbox.Exempt, R-N): a protected
// folder or root itself (~/Documents, /Volumes), a folder holding one (a
// home), or a link resolving to one reopens nothing. Every other protected
// folder, and every sandbox-denied secret, stays denied — the secrets'
// aliases are found again with the allowed folder walkable, so a
// credential folder linked into the workbench is denied where it lands. A
// cwd outside the protected folders changes nothing.
func (s *ChildSandbox) WithCwd(cwd string) *ChildSandbox {
	c := *s
	c.cwds = nil
	if cwd == "" || !filepath.IsAbs(cwd) {
		return &c
	}
	// Only where cwd leads: a link's own path, lexically inside a protected
	// folder, is never taken for the folder it resolves to (a link at
	// ~/Documents/x back to ~/Documents reopens nothing).
	target := filepath.Clean(cwd)
	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		target = resolved
	}
	c.cwds = chatsandbox.Exempt([]string{target}, s.homes)
	if len(c.cwds) > 0 {
		// Cannot fail where NewChildSandboxAt's own call did not: keep its
		// list then, never a shorter one.
		if secrets, err := sandboxDeniedSecrets(s.homes, c.cwds...); err == nil {
			c.secrets = secrets
		}
	}
	return &c
}

// sandboxDeniedSecrets are the sandbox-denied secret paths of this account
// (chatsandbox.SecretPaths) and of homes, each also where its symlinks lead
// now — through the allowed folders too (WithCwd's). A Prefix family
// cannot be one: the profile denies whole paths.
func sandboxDeniedSecrets(homes []string, allowed ...string) ([]string, error) {
	list := append(slices.Clone(chatsandbox.SecretPaths), chatsandbox.ExpandSecrets(homes)...)
	var out []string
	for _, sp := range chatsandbox.WithAliases(list, append(chatsandbox.AccountHomes(), homes...), allowed...) {
		if sp.Kind != chatsandbox.SandboxDenied {
			continue
		}
		if sp.Prefix {
			return nil, fmt.Errorf("the file sandbox cannot deny the secret family %s*", sp.Path)
		}
		if !slices.Contains(out, sp.Path) {
			out = append(out, sp.Path)
		}
	}
	return out, nil
}

// withResolved is paths plus the symlink-resolved spelling of each that has
// a different one.
func withResolved(paths []string) []string {
	out := slices.Clone(paths)
	for _, p := range paths {
		if resolved, err := filepath.EvalSymlinks(p); err == nil && !slices.Contains(out, resolved) {
			out = append(out, resolved)
		}
	}
	return out
}

// command wraps bin and args in the sandbox: the program to start and its
// argv. Home paths travel as -D parameters, never inside the profile text.
func (s *ChildSandbox) command(bin string, args []string) (string, []string) {
	argv := make([]string, 0, 2*(len(s.homes)+len(s.cwds)+len(s.secrets))+5+len(args))
	for i, h := range s.homes {
		argv = append(argv, "-D", "H"+strconv.Itoa(i)+"="+h)
	}
	for i, c := range s.cwds {
		argv = append(argv, "-D", "C"+strconv.Itoa(i)+"="+c)
	}
	for i, p := range s.secrets {
		argv = append(argv, "-D", "S"+strconv.Itoa(i)+"="+p)
	}
	argv = append(argv, "-p", s.profile(), "--", bin)
	return s.exec, append(argv, args...)
}

// Command is command for the other children that load the owner's claude.ai
// connectors outside the chat (the Slack Live probe, an automation agent()
// child on Live): they get the same file sandbox (CHAT-05).
func (s *ChildSandbox) Command(bin string, args []string) (string, []string) {
	return s.command(bin, args)
}

// profile is the SBPL text: everything allowed except file reads, writes and
// existence tests under the roots and each home's protectedHomeDirs; then
// the chat's folder allowed again (cwds); then the secrets denied. The last
// matching rule wins, so a secret stays denied inside an allowed folder.
func (s *ChildSandbox) profile() string {
	const ops = "file-read* file-write* file-test-existence"
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n(deny " + ops)
	for _, root := range s.roots {
		fmt.Fprintf(&b, "\n  (subpath %q)", root)
	}
	for i := range s.homes {
		for _, d := range protectedHomeDirs {
			fmt.Fprintf(&b, "\n  (subpath (string-append (param \"H%d\") %q))", i, "/"+d)
		}
	}
	b.WriteString(")\n")
	writeParamRule(&b, "allow "+ops, "C", len(s.cwds))
	writeParamRule(&b, "deny "+ops, "S", len(s.secrets))
	return b.String()
}

// writeParamRule writes one rule over the subpaths of parameters
// <prefix>0…<prefix>n-1; nothing when n is 0.
func writeParamRule(b *strings.Builder, rule, prefix string, n int) {
	if n == 0 {
		return
	}
	b.WriteString("(" + rule)
	for i := range n {
		fmt.Fprintf(b, "\n  (subpath (param \"%s%d\"))", prefix, i)
	}
	b.WriteString(")\n")
}
