package codexrun

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"
)

// staleAge keeps the sweep off a socket another codex-run is just opening.
const staleAge = time.Minute

var socketNames = regexp.MustCompile(`^cx-[0-9a-f]{8}$`)

func newSocketName() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b) // never fails
	return "cx-" + hex.EncodeToString(b)
}

// sweep removes the socket links in dir that a killed codex-run left:
// links with its names, older than staleAge, that no app-server answers.
// Best effort: what it cannot read or remove stays for the next start.
func sweep(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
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
