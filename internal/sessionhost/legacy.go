package sessionhost

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"time"
)

// legacyTimeout bounds one legacy host's dial, hello and list (#3134): a
// legacy host that listens but does not answer is an error after it, never
// a wait without end. A var for the tests.
var legacyTimeout = 3 * time.Second

// LegacyTimeout is the bound of one legacy host exchange (dial, hello, a
// list): a caller's own exchanges with a legacy host use it too.
func LegacyTimeout() time.Duration { return legacyTimeout }

// legacyUID is the user an earlier host must belong to: a socket another
// user owns (anyone may create one in /tmp) is not ours and is never asked
// (codex review). A var for the tests.
var legacyUID = os.Getuid

// SetLegacyTimeoutForTest sets legacyTimeout for a test of another package
// (a hung earlier host); restore puts it back.
func SetLegacyTimeoutForTest(d time.Duration) (restore func()) {
	prev := legacyTimeout
	legacyTimeout = d
	return func() { legacyTimeout = prev }
}

// LegacySockets is the darwin host sockets of earlier builds a live run may
// still sit in (#3134): before ask #2687 a client without TMPDIR (a CLI run
// inside an agent session) started its host at /tmp, and one with another
// TMPDIR in that folder. It is the /tmp socket and the one in os.TempDir(),
// without primary and without repeats; nil off darwin and when SocketEnv
// overrides the socket (a pinned host has no legacy one). Nothing ever
// starts a host on these sockets: they are only asked. Swift twin:
// SessionHostPaths.legacySocketPaths (testdata/paths.json "legacy").
func LegacySockets(primary string) []string {
	if os.Getenv(SocketEnv) != "" {
		return nil
	}
	return legacySocketsFor(runtime.GOOS, primary, os.TempDir())
}

// legacySocketsFor is LegacySockets over its inputs.
func legacySocketsFor(goos, primary, processTemp string) []string {
	if goos != "darwin" {
		return nil
	}
	var out, seen []string
	seen = append(seen, canonicalSocket(primary))
	for _, dir := range []string{"/tmp", processTemp} {
		s := SocketPath(BundleID, dir)
		if c := canonicalSocket(s); !slices.Contains(seen, c) {
			seen = append(seen, c)
			out = append(out, s)
		}
	}
	return out
}

// canonicalSocket is socket with its folder's symlinks resolved (/tmp and
// /private/tmp, /var and /private/var are one folder on darwin), else
// cleaned: two spellings of one socket are one host.
func canonicalSocket(socket string) string {
	if dir, err := filepath.EvalSymlinks(filepath.Dir(socket)); err == nil {
		return filepath.Join(dir, filepath.Base(socket))
	}
	return filepath.Clean(socket)
}

// ownedOnBothEnds: the path itself and the socket it leads to are uid's.
func ownedOnBothEnds(link, target fs.FileInfo, uid int) bool {
	return ownedBy(link, uid) && ownedBy(target, uid)
}

// ownedBy reports whether fi belongs to uid.
func ownedBy(fi fs.FileInfo, uid int) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == uid
}

// LegacyRun is a live run in a legacy host and the socket that host answers
// on.
type LegacyRun struct {
	Socket string
	Info   SessionInfo
}

// DialLegacy connects to the legacy host on socket and never starts one.
// (nil, nil) when no host of ours serves it: no socket file, a path that is
// not ours on both ends (the link and the socket it leads to), a link that
// does not resolve, or nothing listening on it (a stale file a crashed host
// left). A host that does not answer within
// legacyTimeout, refuses the handshake (a v1 host) or drops it is an error
// naming the socket: it may still own a run.
func DialLegacy(ctx context.Context, socket string) (*Client, error) {
	// Ours on both ends, the path first: a path another user made (a
	// symlink, maybe to our own primary socket or to somewhere we cannot
	// read) is not our host, whatever it leads to. Then what it leads to:
	// a dangling link, a link loop or a link through a plain file is no
	// socket, one that cannot be read otherwise may still be a host (an
	// error), and the socket's binder must be us.
	link, err := os.Lstat(socket)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, legacyError(socket, err)
	}
	if !ownedBy(link, legacyUID()) {
		return nil, nil
	}
	target, err := os.Stat(socket)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil
	}
	if err != nil {
		return nil, legacyError(socket, err) // unreadable: may still be a host
	}
	if !ownedOnBothEnds(link, target, legacyUID()) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, legacyTimeout)
	defer cancel()
	c, err := Dial(ctx, socket)
	if err != nil {
		if nothingAnswers(err) {
			return nil, nil
		}
		return nil, legacyError(socket, err)
	}
	return c, nil
}

// LegacyLive is scope's live (not exited) runs in every legacy host of
// sockets, each with its socket; a host DialLegacy finds absent adds none.
// The error is the first host that could not be asked (or listed): the
// caller cannot tell whether a row runs there.
func LegacyLive(ctx context.Context, sockets []string, scope string) ([]LegacyRun, error) {
	var out []LegacyRun
	for _, socket := range sockets {
		list, err := legacyList(ctx, socket)
		if err != nil {
			return nil, err
		}
		for _, info := range list {
			if info.Scope == scope && !info.Exited {
				out = append(out, LegacyRun{Socket: socket, Info: info})
			}
		}
	}
	return out, nil
}

// legacyList is the legacy host's whole list (nil when it is absent).
func legacyList(ctx context.Context, socket string) ([]SessionInfo, error) {
	c, err := DialLegacy(ctx, socket)
	if err != nil || c == nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	lctx, cancel := context.WithTimeout(ctx, legacyTimeout)
	defer cancel()
	list, err := c.List(lctx)
	if err != nil {
		return nil, legacyError(socket, err)
	}
	return list, nil
}

func legacyError(socket string, err error) error {
	return fmt.Errorf("the earlier session host at %s does not answer: %w", socket, err)
}

// ScopeLiveRows is the rows of scope with a live run in the host on primary
// or in its earlier hosts (LegacySockets(primary), #3134). It never starts a
// host: no socket file at primary is no run there. For readers that count
// live sessions (a folder remove, a bench merge).
func ScopeLiveRows(ctx context.Context, primary, scope string) (map[int64]bool, error) {
	return scopeLiveRows(ctx, primary, LegacySockets(primary), scope)
}

// LiveRows is ScopeLiveRows of the host at the default socket for the
// workspace whose database is at dbPath.
func LiveRows(dbPath string) func(context.Context) (map[int64]bool, error) {
	return func(ctx context.Context) (map[int64]bool, error) {
		socket, err := DefaultSocket()
		if err != nil {
			return nil, err
		}
		return ScopeLiveRows(ctx, socket, Scope(dbPath))
	}
}

func scopeLiveRows(ctx context.Context, primary string, legacySockets []string, scope string) (map[int64]bool, error) {
	rows := map[int64]bool{}
	if _, err := os.Stat(primary); !errors.Is(err, fs.ErrNotExist) {
		c, err := Dial(ctx, primary)
		if err != nil {
			return nil, err
		}
		list, err := c.List(ctx)
		_ = c.Close()
		if err != nil {
			return nil, err
		}
		for _, info := range list {
			if info.Scope == scope && !info.Exited {
				rows[info.Row] = true
			}
		}
	}
	legacy, err := LegacyLive(ctx, legacySockets, scope)
	if err != nil {
		return nil, err
	}
	for _, r := range legacy {
		rows[r.Info.Row] = true
	}
	return rows, nil
}
