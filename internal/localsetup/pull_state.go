package localsetup

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"watchtower/internal/fsutil"
)

// PullState.State. PullRunning while nobody holds the lock is a download that
// was stopped: its process ended.
const (
	PullRunning   = "running"
	PullDone      = "done"
	PullFailed    = "failed"
	PullCancelled = "cancelled"
)

// PullState.ErrorKind of a failed download.
const (
	PullOffline = "offline" // no internet connection
	PullStalled = "stalled" // no progress for Puller.Stall
	PullPolicy  = "policy"  // the organization turned local AI off
	PullServer  = "server"  // what we found out ourselves, in our words
	PullOther   = "other"   // anything else, in Ollama's words
)

// PullState is the one model download of this computer, the last one when none
// runs. Only the holder of the lock writes it.
type PullState struct {
	ID        string `json:"id"` // new for each download; one that is continued or taken over keeps it
	Model     string `json:"model"`
	State     string `json:"state"`
	Done      int64  `json:"done"` // bytes
	Total     int64  `json:"total"`
	Error     string `json:"error"` // Ollama's words where it said something
	ErrorKind string `json:"error_kind"`
}

func (s PullState) final() bool { return s.State != PullRunning }

func pullLock(dir string) string { return filepath.Join(dir, "ai-local-pull.lock") }
func pullFile(dir string) string { return filepath.Join(dir, "ai-local-pull.json") }
func cancelFile(dir, id string) string {
	return filepath.Join(dir, "ai-local-pull-"+id+".cancel")
}

// pullID also keeps a damaged state from naming a file elsewhere.
var pullID = regexp.MustCompile(`^[0-9a-f]{16}$`)

func newPullID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return hex.EncodeToString(b)
}

// ReadPull is the state of the download in dir. live: a process works on it,
// so PullRunning without live is a stopped download. ok is false when there is
// none or its file is damaged.
func ReadPull(dir string) (state PullState, live, ok bool) {
	live = pullLive(dir)
	state, ok = readPullFile(dir)
	if !live && ok && !state.final() {
		// One that began between the two looks is no stopped one.
		live = pullLive(dir)
		state, ok = readPullFile(dir)
	}
	return state, live, ok
}

// pullLive takes a lock that cannot be probed for a free one: whoever wants to
// write has to get it anyway. Two looks at once do not see each other, and a
// new download outwaits them (pullPatience).
func pullLive(dir string) bool {
	held, err := fsutil.ProbeLockFileShared(pullLock(dir))
	return err == nil && held
}

func readPullFile(dir string) (PullState, bool) {
	data, err := os.ReadFile(pullFile(dir))
	if err != nil {
		return PullState{}, false
	}
	var s PullState
	if json.Unmarshal(data, &s) != nil || !pullID.MatchString(s.ID) || s.Model == "" || s.Done < 0 || s.Total < 0 {
		return PullState{}, false
	}
	switch s.State {
	case PullRunning, PullDone, PullFailed, PullCancelled:
		return s, true
	}
	return PullState{}, false
}

func writePullFile(dir string, s PullState) error {
	data, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("marshaling the download's state: %w", err)
	}
	return fsutil.WriteFileAtomic(pullFile(dir), data, 0o600)
}

func cancelAsked(dir, id string) bool {
	_, err := os.Stat(cancelFile(dir, id))
	return err == nil
}

func askCancel(dir, id string) error {
	f, err := os.OpenFile(cancelFile(dir, id), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("asking for the cancel: %w", err)
	}
	return f.Close()
}

// removeCancels deletes the requests to cancel earlier downloads. Only a new
// download may, with the lock held.
func removeCancels(dir string) error {
	files, err := filepath.Glob(cancelFile(escapeGlob(dir), "*"))
	if err != nil {
		return fmt.Errorf("listing old cancel requests: %w", err)
	}
	for _, f := range files {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("removing an old cancel request: %w", err)
		}
	}
	return nil
}

var globMeta = regexp.MustCompile(`[*?\[\\]`)

func escapeGlob(path string) string { return globMeta.ReplaceAllString(path, `\$0`) }
