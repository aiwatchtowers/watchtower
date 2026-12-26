package codexrun

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// staleAge keeps the sweep off a socket another codex-run is just opening.
const staleAge = time.Minute

var socketNames = regexp.MustCompile(`^cx-[0-9a-f]{8}$`)

// relayNames are the relays' sockets, each beside its app-server's link.
var relayNames = regexp.MustCompile(`^cx-[0-9a-f]{8}` + relaySuffix + `$`)

// nativeNames are the relays' own links to their gates.
var nativeNames = regexp.MustCompile(`^cx-[0-9a-f]{8}` + relayNative + `$`)

// gateNames are the relays' gates, each beside its app-server's link.
var gateNames = regexp.MustCompile(`^cx-[0-9a-f]{8}` + relayGate + `$`)

func newSocketName() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b) // never fails
	return "cx-" + hex.EncodeToString(b)
}

// sweep removes what a killed codex-run left in dir. First its socket
// links: those with its names, older than staleAge, that no app-server
// answers. Then the relay sockets, the gates and the relays' own links of
// those runs: older than staleAge, with no app-server link beside them.
// These are never dialled, since a live relay would take the dial for its
// screen. Best effort: what it cannot read or remove stays for the next
// start.
func sweep(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	sweepLinks(dir, entries, now)
	for _, e := range entries {
		var suffix string
		switch {
		case e.Type() == os.ModeSocket && relayNames.MatchString(e.Name()):
			suffix = relaySuffix
		case e.Type() == os.ModeSocket && gateNames.MatchString(e.Name()):
			suffix = relayGate
		case e.Type() == os.ModeSymlink && nativeNames.MatchString(e.Name()):
			suffix = relayNative
		default:
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) <= staleAge {
			continue
		}
		link := filepath.Join(dir, strings.TrimSuffix(e.Name(), suffix))
		if _, err := os.Lstat(link); errors.Is(err, fs.ErrNotExist) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func sweepLinks(dir string, entries []os.DirEntry, now time.Time) {
	for _, e := range entries {
		if e.Type() != os.ModeSymlink || !socketNames.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) <= staleAge {
			continue
		}
		link := filepath.Join(dir, e.Name())
		if !refuses(link) {
			continue
		}
		target, err := os.Readlink(link)
		if err != nil {
			continue
		}
		removeSocket(link, target)
	}
}

// refuses reports that nothing listens behind link: nobody accepts, the
// target is missing, or it is no socket.
func refuses(link string) bool {
	conn, err := net.Dial("unix", link)
	if err == nil {
		_ = conn.Close()
		return false
	}
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOTSOCK)
}

// removeSocket removes link and, when it is a socket Codex made for this
// user, the target behind it. Both may be gone already.
func removeSocket(link, target string) {
	if ownCodexSocket(target) {
		_ = os.Remove(target)
	}
	_ = os.Remove(link)
}

// ownCodexSocket: target is a socket of this user directly inside this
// user's codex-daemon-<uid> folder, where Codex keeps the sockets its
// --listen links point at.
func ownCodexSocket(target string) bool {
	dir := filepath.Dir(target)
	if !filepath.IsAbs(target) || filepath.Base(dir) != "codex-daemon-"+strconv.Itoa(os.Getuid()) {
		return false
	}
	return ownOfType(dir, os.ModeDir) && ownOfType(target, os.ModeSocket)
}

func ownOfType(path string, want os.FileMode) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Type() != want {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
