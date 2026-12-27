package sessionstart

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
	"watchtower/internal/harness/agy"
)

const (
	agyConversation = "00000000-0000-4000-8000-0000000000a1"
	agyFreshNoID    = "This Antigravity session started fresh: it has no saved conversation yet. Your next message begins a new conversation."
	agyFreshGone    = "This Antigravity session started fresh: its saved conversation is gone. Your next message begins a new conversation."
)

// agyPort is a Port whose agy is the test's stub, over a temporary HOME.
func (w *world) agyPort() *Port {
	w.t.Helper()
	w.t.Setenv("HOME", w.t.TempDir())
	bin := filepath.Join(w.stub, "bin", "agy")
	writeScript(w.t, bin, "out='"+w.stub+"'\nrow=\"$"+SessionRowEnv+"\"\n"+
		"printf '%s\\n' \"$@\" > \"$out/argv.$row\"\nstty raw -echo\nexec cat >> \"$out/pty.$row\"\n")
	d := w.deps()
	d.LaunchWatch = time.Nanosecond
	d.LaunchArgs = func(_ context.Context, agent agentkind.Kind, _ int64) (devpack.LaunchArgs, error) {
		if agent != agentkind.Kind(agy.ID) {
			return devpack.LaunchArgs{}, errors.New("asked for " + string(agent))
		}
		return devpack.LaunchArgs{Binary: bin, Args: []string{"--mode", "accept-edits"}, SessionFlag: "-r", PromptFlag: "-i"}, nil
	}
	p := NewPort(d, nil)
	w.t.Cleanup(func() { _ = p.Close() })
	return p
}

// agyRow is a stopped agy session with everything a run leaves on its row.
func (w *world) agyRow(id, transcript string) int64 {
	w.t.Helper()
	res, err := w.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id,
		agent_transcript_path, agent_turn_end, agent_tool_run, agent_turns, start_notice)
		VALUES (?, ?, 'T', ?, NULLIF(?, ''), NULLIF(?, ''), 'end', 1, '[]', 'Placed.')`,
		w.wb, string(agy.ID), w.folder, id, transcript)
	require.NoError(w.t, err)
	row, err := res.LastInsertId()
	require.NoError(w.t, err)
	return row
}

func (w *world) conversation(row int64) (id, transcript string) {
	w.t.Helper()
	require.NoError(w.t, w.db.QueryRow(`SELECT COALESCE(agent_session_id, ''), COALESCE(agent_transcript_path, '')
		FROM terminal_sessions WHERE id = ?`, row).Scan(&id, &transcript))
	return id, transcript
}

func agyTranscript(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	require.NoError(t, os.WriteFile(path, []byte("{}\n"), 0o600))
	return path
}

// A session that never got its id opens again without -r: agy takes an empty
// value for a new conversation, and the row says that it started fresh.
func TestAgyResumeWithoutIDStartsFresh(t *testing.T) {
	w := newWorld(t)
	p := w.agyPort()
	row := w.agyRow("", "")
	require.NoError(t, p.Resume(context.Background(), row))
	w.launched(row)
	assert.Equal(t, "--mode\naccept-edits", w.stubFile("argv", row))
	assert.Equal(t, "Placed. "+agyFreshNoID, w.startNotice(row))
}

// agy opens an unknown id as an empty conversation, without an error: a row
// whose transcript is gone starts fresh, says so, and gives its id up for the
// new conversation's.
func TestAgyResumeMissingTranscriptStartsFresh(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "gone")
	file := agyTranscript(t)
	for name, transcript := range map[string]string{
		"the file is gone":      filepath.Join(gone, "transcript_full.jsonl"),
		"its folder is a file":  filepath.Join(file, "transcript_full.jsonl"),
		"no path was ever kept": "",
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			p := w.agyPort()
			row := w.agyRow(agyConversation, transcript)
			require.NoError(t, p.Resume(context.Background(), row))
			w.launched(row)
			assert.Equal(t, "--mode\naccept-edits", w.stubFile("argv", row))
			assert.Equal(t, "Placed. "+agyFreshGone, w.startNotice(row))
			id, path := w.conversation(row)
			assert.Empty(t, id)
			assert.Empty(t, path)
			var left int
			require.NoError(t, w.db.QueryRow(`SELECT COUNT(*) FROM terminal_sessions WHERE id = ?
				AND (agent_turn_end IS NOT NULL OR agent_tool_run != 0 OR agent_turns IS NOT NULL)`, row).Scan(&left))
			assert.Zero(t, left, "the old conversation's state stays on the row")
		})
	}
}

// A transcript that is there resumes, and takes back what an earlier fresh
// start said; so does one that cannot be looked at, which proves nothing.
func TestAgyResumeKeepsAConversationThatIsThere(t *testing.T) {
	locked := filepath.Join(t.TempDir(), "locked")
	require.NoError(t, os.Mkdir(locked, 0o700))
	hidden := filepath.Join(locked, "transcript_full.jsonl")
	require.NoError(t, os.WriteFile(hidden, nil, 0o600))
	require.NoError(t, os.Chmod(locked, 0))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	for name, transcript := range map[string]string{"there": agyTranscript(t), "unreadable": hidden} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			p := w.agyPort()
			row := w.agyRow(agyConversation, transcript)
			_, err := w.db.Exec(`UPDATE terminal_sessions SET start_notice = ? WHERE id = ?`, "Placed. "+agyFreshGone, row)
			require.NoError(t, err)
			require.NoError(t, p.Resume(context.Background(), row))
			w.launched(row)
			assert.Equal(t, "--mode\naccept-edits\n-r\n"+agyConversation, w.stubFile("argv", row))
			assert.Equal(t, "Placed.", w.startNotice(row))
			id, path := w.conversation(row)
			assert.Equal(t, agyConversation, id)
			assert.Equal(t, transcript, path)
		})
	}
}

// The Desktop's Start fresh or a hook stored another conversation after this
// reopen's touch: that one is not taken off the row.
func TestAgyResumeFreshLeavesALaterConversation(t *testing.T) {
	w := newWorld(t)
	row := w.agyRow(agyConversation, "")
	var gen int64
	require.NoError(t, w.db.QueryRow(`SELECT launch_gen FROM terminal_sessions WHERE id = ?`, row).Scan(&gen))
	const later = "00000000-0000-4000-8000-0000000000a2"
	_, err := w.db.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, later, row)
	require.NoError(t, err)
	got, err := w.deps().conversationToResume(context.Background(), row, agentkind.Kind(agy.ID),
		db.SessionLaunch{Gen: gen, Conversation: agyConversation}, "")
	require.NoError(t, err)
	assert.Empty(t, got)
	id, _ := w.conversation(row)
	assert.Equal(t, later, id)
}

// Every other agent resumes by its id alone: its row's transcript path is no
// reason to start fresh.
func TestResumeOfOtherAgentsDoesNotLookAtTheStoredPath(t *testing.T) {
	w := newWorld(t)
	for _, h := range harness.All() {
		if h.ID() == agy.ID {
			continue
		}
		got, err := w.deps().conversationToResume(context.Background(), 0, agentkind.Kind(h.ID()),
			db.SessionLaunch{Conversation: agyConversation}, "/nowhere/at/all")
		require.NoError(t, err, h.ID())
		assert.Equal(t, agyConversation, got, h.ID())
	}
}

// PrepareSession hands the module the folder agy asks its trust question for
// (links resolved) and the repository a linked worktree belongs to: a linked
// worktree of a trusted checkout is trusted, whoever launches it.
func TestAgyPrepareSessionTrustsALinkedWorktree(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	main, wt := filepath.Join(realPath(t, t.TempDir()), "main"), filepath.Join(realPath(t, t.TempDir()), "wt")
	git := func(args ...string) {
		out, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	git("init", "-q", main)
	git("-C", main, "commit", "-q", "--allow-empty", "-m", "x")
	git("-C", main, "worktree", "add", "-q", wt)
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(wt, link))
	settings := filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(settings), 0o700))
	raw, err := json.Marshal(map[string]any{"trustedWorkspaces": []string{main}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(settings, raw, 0o600))

	_, err = PrepareSession(context.Background(), string(agy.ID), link, harness.PrepareInput{}, 1)
	require.NoError(t, err)
	raw, err = os.ReadFile(settings)
	require.NoError(t, err)
	var got struct{ TrustedWorkspaces []string }
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.Equal(t, []string{main, wt}, got.TrustedWorkspaces)
}
