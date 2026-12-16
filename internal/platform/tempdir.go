package platform

import (
	"log"
	"os"
	"runtime"
	"sync"
)

// SocketTempDir is the temp folder every socket (and every file the Desktop
// also computes a path for) sits in when it does not fit its own folder: the
// session host's socket, the chat engine's chat.sock and session-socket
// fallback, the tower socket's fallback. It reads the folder as the
// Desktop's NSTemporaryDirectory() does: $TMPDIR when set, else the per-user
// temp folder (confstr _CS_DARWIN_USER_TEMP_DIR on darwin), and os.TempDir()
// only when there is none (off darwin, a darwin build without cgo, or
// confstr failing — then Foundation says /tmp too).
//
// A hosted agent session runs without TMPDIR, so os.TempDir() alone says
// /tmp there: a CLI run inside a session resolved another socket than the
// Desktop and the daemon (#3056, #3059).
func SocketTempDir() string {
	return socketTempDir(os.Getenv, userTempDirOnce, os.TempDir)
}

// UserTempDir is the per-user temp folder (confstr _CS_DARWIN_USER_TEMP_DIR
// on darwin), read once per process and never from TMPDIR; an error off
// darwin and on a darwin build without cgo. The session host's socket
// folder on darwin (#3134, ask #2687).
func UserTempDir() (string, error) { return userTempDirOnce() }

// userTempDirOnce reads the per-user folder once per process (it never
// changes). A darwin failure is logged once: the sockets then fall back to
// os.TempDir() and may disagree with the Desktop, which would bring #3056
// back without a trace.
var userTempDirOnce = sync.OnceValues(func() (string, error) {
	d, err := userTempDir()
	if err != nil && runtime.GOOS == "darwin" {
		log.Printf("platform: no per-user temp folder (%v); sockets fall back to %s", err, os.TempDir())
	}
	return d, err
})

// socketTempDir is SocketTempDir over its inputs.
func socketTempDir(getenv func(string) string, user func() (string, error), fallback func() string) string {
	if d := getenv("TMPDIR"); d != "" {
		return d
	}
	if d, err := user(); err == nil && d != "" {
		return d
	}
	return fallback()
}
