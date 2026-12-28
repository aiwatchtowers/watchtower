package agy

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Every LLM call of ours, chat and background alike, runs on a private agy
// root, never on the owner's ~/.gemini. So none of the owner's settings, MCP
// servers, hooks or saved approvals reach a call, and our conversations stay
// out of the owner's list. A call whose root cannot be made, or that agy
// refuses, fails: it is never repeated on the normal root.
//
// Each agy process has a root of its own, a fresh 0700 folder
// <HOME>/<privateHome>/<random>, removed whole when the process group is gone.
// So the prompts and answers agy writes there do not outlive the process. That
// is one call, or a chat for as long as it keeps its process.
//
// agy's sign-in works from any root, but not from another HOME. So HOME stays,
// and the root is given by two flags that must be relative to it (L0 facts).
//
// Writers: Watchtower writes two files into a root, each once and before its agy
// starts: the settings with the permission rules, and the agent file
// (writeConfig). From then on the agy process started with the root, with its
// children, writes what is in it, and may rewrite those two too.
//
// Removers: the Watchtower process that made it, and the sweep that every
// Watchtower process runs before it makes a new one. The maker holds a flock
// on the folder itself, and the sweep removes only what it can lock: so a held
// root always wins over a sweep, and of two removers the one with the lock
// works while the other passes by. The kernel drops the lock when its process
// dies, so a killed Watchtower's root goes with the next call. An agy that
// outlives a killed Watchtower ends with its stdin; it can lose its root
// before that, which is meant. The same scheme as the Copilot module's home
// (copilot/private_home.go), whose functions are its own.

// ErrIsolationUnavailable is why a call did not run: agy could not be kept
// apart from the owner's own root.
var ErrIsolationUnavailable = errors.New("isolation_unavailable")

// privateHome is the folder of the private roots, relative to HOME. It is under
// config.DataRoot, which Time Machine passes over with all that is in it; its
// dot keeps it from being taken for a workspace. Nothing else is kept in it:
// the sweep removes whatever nobody holds.
const privateHome = ".local/share/watchtower/.agy-home"

// The two folders agy gets in a private root, the second inside the first: agy
// resolves --app-data-dir under the folder of --gemini-dir. Signed-in turns of
// agy 1.5.30 ran with both (2026-12-26).
const (
	geminiFolder = "gemini" // --gemini-dir
	dataFolder   = "data"   // --app-data-dir
)

// settingsFile is agy's settings, in the data folder.
const settingsFile = "settings.json"

// The permission rules of a root. Without them agy reads files without asking,
// and tells of a read only when it is done (toolGuard). With our server mounted
// agy has to read the descriptions of its tools and their long results, so it
// asks for a read and the guard answers first; a deny would win over the ask.
// Any other call has no tools, a chat's too, and its reads are denied.
//
// Live runs of agy 1.5.30 (2026-12-26): under the ask rule it asked for reads,
// and under the deny one it refused them, each inside the call's folder and
// outside it. With writes and commands denied it did neither. Both texts also
// ran with their agent file (agentText). With the server a read that we denied
// returned nothing. Without it the model called no tool at all, so the deny of
// reads was not reached there; it was seen to refuse them only without this
// agent file (capture acp_deny_rule_read). read_url and execute_url were never
// seen to stop a call, because the agent had no such tool. No rule covers
// search_web: it ran with all of these denied (capture
// acp_deny_rules_search_web). The agent file is what takes that tool away.
const (
	mountedRules = `{"permissions":{"ask":["read_file(*)"],"deny":["write_file(*)","command(*)","read_url(*)","execute_url(*)"]}}`
	noToolRules  = `{"permissions":{"deny":["read_file(*)","write_file(*)","command(*)","read_url(*)","execute_url(*)"]}}`
)

// The agent a call runs as (--agent), from <gemini folder>/config/agents: it
// has the tools of the call and no web search.
//
// Live runs of agy 1.5.30 (2026-12-26): a call with our server needs the
// default components, or the model does not know our tools' names; left with
// them were read_file, call_mcp_tool, list_resources, read_resource and
// manage_task. A call without the server had manage_task alone. A name in tools
// that agy does not know fails every turn (executorFailure).
//
// agy says nothing when it does not find the agent: it runs its default one
// with every tool, search_web too. A later agy could ignore the file in the
// same way. toolGuard is there for both.
const (
	agentName    = "watchtower-text"
	configFolder = "config" // in the gemini folder
	agentsFolder = "agents" // in the config folder
	agentFile    = agentName + ".md"
)

// agentText is the agent file; mounted: the call has our server. Our system
// prompt is not in it: that goes with the prompt (promptBlocks).
func agentText(mounted bool) string {
	exclude, tools := "true", "[]"
	if mounted {
		exclude, tools = "false", "["+readTool+"]"
	}
	return "---\nname: " + agentName + "\ndescription: Answers in text\nmainAgent: true\nsubagent: false\n" +
		"excludeDefaultComponents: " + exclude + "\ntools: " + tools + "\n---\nYou answer the user in text.\n"
}

// privateRoot is the root of one agy process, held until remove.
type privateRoot struct {
	path string
	name string
	base *os.Root
	held *os.File
}

// maxRootTries bounds the names tried when another call's sweep takes a new
// folder before its lock is on.
const maxRootTries = 10

// newPrivateRoot sweeps the roots that nobody holds and makes one in the HOME
// of env.
func newPrivateRoot(env []string) (*privateRoot, error) {
	home := envValue(env, "HOME")
	if !filepath.IsAbs(home) {
		return nil, errors.New("HOME is not an absolute path")
	}
	path := filepath.Join(home, privateHome)
	// Before anything is created, chmod-ed or swept.
	if err := apartFromOwner(path, filepath.Join(home, ".gemini")); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	// Before anything is swept.
	if err := narrow(path); err != nil {
		return nil, err
	}
	base, err := openBase(path)
	if err != nil {
		return nil, err
	}
	sweepRoots(base)
	for range maxRootTries {
		name := randomName()
		if err := base.Mkdir(name, 0o700); err != nil {
			_ = base.Close()
			return nil, err
		}
		held, err := holdRoot(base, name)
		if err != nil {
			noteLeft(base.RemoveAll(name))
			_ = base.Close()
			return nil, err
		}
		if held != nil {
			return &privateRoot{path: filepath.Join(path, name), name: name, base: base, held: held}, nil
		}
	}
	_ = base.Close()
	return nil, errors.New("the private folder could not be locked")
}

// flags puts an agy process on the root and on its agent.
func (r *privateRoot) flags() []string {
	at := privateHome + "/" + r.name + "/"
	return []string{"--gemini-dir", at + geminiFolder, "--app-data-dir", dataFolder, "--agent", agentName}
}

// writeConfig puts the settings and the agent file into the root; mounted: the
// call has our server. Call it before agy starts. It makes the folders and the
// files itself: anything already at one of the names, a link too, is an error.
func (r *privateRoot) writeConfig(mounted bool) error {
	rules := noToolRules
	if mounted {
		rules = mountedRules
	}
	gemini := r.name + "/" + geminiFolder
	data, config := gemini+"/"+dataFolder, gemini+"/"+configFolder
	agents := config + "/" + agentsFolder
	for _, dir := range []string{gemini, data, config, agents} {
		if err := r.base.Mkdir(dir, 0o700); err != nil {
			return err
		}
	}
	foldersMade(r)
	if err := r.writeNew(data+"/"+settingsFile, rules); err != nil {
		return err
	}
	return r.writeNew(agents+"/"+agentFile, agentText(mounted))
}

// writeNew writes a file that is not there yet.
func (r *privateRoot) writeNew(path, text string) error {
	f, err := r.base.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = writeFile(f, text)
	return errors.Join(err, f.Close())
}

// remove removes the root. Call it once, when the process group is gone. What
// cannot be removed is left to the next sweep.
func (r *privateRoot) remove() {
	noteLeft(r.base.RemoveAll(r.name))
	_ = r.held.Close() // drops the lock
	_ = r.base.Close()
}

// holdRoot locks the folder name of base. It is nil without an error when
// somebody holds the folder, it is gone or it is no folder; an error is of a
// folder that could not be opened or locked. The caller closes the result.
func holdRoot(base *os.Root, name string) (*os.File, error) {
	if info, err := base.Lstat(name); err != nil || !info.IsDir() {
		return nil, unlessGone(err)
	}
	f, err := base.Open(name)
	if err != nil {
		return nil, unlessGone(err)
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		// Still the folder at that name, not one a sweep has just removed.
		var opened, now fs.FileInfo
		if opened, err = f.Stat(); err == nil {
			now, err = base.Lstat(name)
		}
		if err == nil && os.SameFile(opened, now) {
			return f, nil
		}
	}
	_ = f.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, nil
	}
	return nil, unlessGone(err)
}

func unlessGone(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// sweepRoots removes everything in base but the held roots. A link is removed
// itself, never followed. What cannot be opened is logged and left.
func sweepRoots(base *os.Root) {
	entries, err := fs.ReadDir(base.FS(), ".")
	noteLeft(err)
	for _, e := range entries {
		if !e.IsDir() {
			noteLeft(base.RemoveAll(e.Name()))
			continue
		}
		held, err := holdRoot(base, e.Name())
		noteLeft(err)
		if held != nil {
			noteLeft(base.RemoveAll(e.Name()))
			_ = held.Close()
		}
	}
}

// apartFromOwner refuses a base that is, holds or lies in the owner's own agy
// folder, links resolved: the sweep would delete the owner's files. A folder
// that is not there is apart. As in the Copilot module, with its two helpers.
func apartFromOwner(base, owner string) error {
	ours, err := resolvePath(base)
	if err != nil {
		return err
	}
	theirs, err := resolvePath(owner)
	if err != nil {
		return err
	}
	if within(ours, theirs) || within(theirs, ours) {
		return errors.New("the private folder and the owner's own Antigravity folder are not apart")
	}
	return nil
}

// resolvePath is path with its links followed; what does not exist yet stays
// as it is spelled.
func resolvePath(path string) (string, error) {
	rest := ""
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		target, err := filepath.EvalSymlinks(p)
		if err == nil {
			return filepath.Join(target, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(p) == p {
			return "", fmt.Errorf("resolving a folder: %w", err)
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// within tells whether child is parent or lies in it. Names that differ only
// in case count as one: most Macs' disks do not tell them apart.
func within(child, parent string) bool {
	info, err := os.Stat(parent)
	for p := child; ; p = filepath.Dir(p) {
		if strings.EqualFold(p, parent) {
			return true
		}
		if err == nil {
			if at, atErr := os.Stat(p); atErr == nil && os.SameFile(at, info) {
				return true
			}
		}
		if filepath.Dir(p) == p {
			return false
		}
	}
}

// openBase opens the folder at path. os.OpenRoot follows a link there, and the
// folder can be swapped after narrow, so what opened is checked.
func openBase(path string) (*os.Root, error) {
	base, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	at, err := os.Lstat(path)
	if err == nil {
		var opened fs.FileInfo
		if opened, err = base.Stat("."); err == nil && !os.SameFile(at, opened) {
			err = errors.New("the private folder was replaced")
		}
	}
	if err != nil {
		_ = base.Close()
		return nil, err
	}
	return base, nil
}

// narrow makes the folder at path 0700. It fails on a link, on anything that
// is no folder and on a folder of another user. All steps are on one open
// folder, so nothing can be swapped in between them.
func narrow(path string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); !ok || int(owner.Uid) != os.Geteuid() {
		return errors.New("the private folder belongs to another user")
	}
	if info.Mode().Perm() == 0o700 {
		return nil
	}
	if err := f.Chmod(0o700); err != nil {
		return err
	}
	if info, err = f.Stat(); err != nil {
		return err
	}
	if info.Mode().Perm() != 0o700 { // a volume without modes
		return fmt.Errorf("the private folder has the mode %o", info.Mode().Perm())
	}
	return nil
}

func randomName() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

// noteLeft logs why private files stayed. Only the system's reason: the names
// of the files are agy's own.
func noteLeft(err error) {
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return
	}
	reason := "unknown reason"
	var errno syscall.Errno
	if errors.As(err, &errno) {
		reason = errno.Error()
	}
	log.Printf("agy: a call's private files were not removed, the next call tries again: %s", reason)
}
