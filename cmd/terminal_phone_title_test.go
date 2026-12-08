package cmd

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
)

// phoneTitleGen records each call's owner text, source and origin.
type phoneTitleGen struct {
	reply  string
	err    error
	calls  []string
	source string
	origin aiconsent.Origin
}

func (g *phoneTitleGen) Generate(ctx context.Context, _, user, _ string) (string, *digest.Usage, string, error) {
	g.calls = append(g.calls, user)
	g.source, _ = digest.SourceFromContext(ctx)
	g.origin, _ = aiconsent.OriginOf(ctx)
	return g.reply, &digest.Usage{}, "", g.err
}

func stubDaemonTerminalTitleGenerator(t *testing.T, gen digest.Generator) {
	t.Helper()
	old := daemonTerminalTitleGenerator
	t.Cleanup(func() { daemonTerminalTitleGenerator = old })
	daemonTerminalTitleGenerator = func(*config.Config) digest.Generator { return gen }
}

func phoneTitleSession(t *testing.T, d *db.DB, kind, titleSource string) int64 {
	t.Helper()
	var sid any
	if kind == "claude" {
		sid = terminalTestSessionUUID
	}
	res, err := d.Exec(`INSERT INTO terminal_sessions (kind, title, title_source, folder_path, claude_session_id)
		VALUES (?, 'New session · 10:00', ?, '/tmp/acme', ?)`, kind, titleSource, sid)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func phoneTitleOf(t *testing.T, d *db.DB, id int64) (title, source string) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT title, title_source FROM terminal_sessions WHERE id = ?`, id).Scan(&title, &source))
	return title, source
}

// #2720: the phone's untargeted start is named after its brief as an owner
// call, only over the provisional title; an owner rename, an earlier AI
// title, a shell row and a blank brief make no call, and a failed call
// leaves the provisional title.
func TestDaemonSessionTitle_NamesAPhoneStartFromItsBrief(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "watchtower.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	gen := &phoneTitleGen{reply: "Dark mode toggle"}
	stubDaemonTerminalTitleGenerator(t, gen)
	name := daemonSessionTitle(&config.Config{}, d)
	ctx := context.Background()

	auto := phoneTitleSession(t, d, "claude", "auto")
	require.NoError(t, name(ctx, auto, "  Add a dark mode toggle  "))
	title, source := phoneTitleOf(t, d, auto)
	assert.Equal(t, "Dark mode toggle", title)
	assert.Equal(t, "ai", source)
	assert.Equal(t, []string{"Add a dark mode toggle"}, gen.calls)
	assert.Equal(t, "terminal.title", gen.source)
	assert.Equal(t, aiconsent.OriginOwner, gen.origin, "the phone's start is the owner's gesture")

	for _, c := range []struct{ kind, source, brief string }{
		{"claude", "user", "Fix it"},
		{"claude", "ai", "Fix it"},
		{"shell", "auto", "Fix it"},
		{"claude", "auto", "  "},
	} {
		id := phoneTitleSession(t, d, c.kind, c.source)
		require.NoError(t, name(ctx, id, c.brief), "%+v", c)
		title, source := phoneTitleOf(t, d, id)
		assert.Equal(t, "New session · 10:00", title, "%+v", c)
		assert.Equal(t, c.source, source, "%+v", c)
	}
	assert.Len(t, gen.calls, 1, "the skipped rows made no model call")

	// A brief past the Mac path's cap reaches the model cut to it.
	long := phoneTitleSession(t, d, "claude", "auto")
	require.NoError(t, name(ctx, long, strings.Repeat("é", terminalTitleOwnerChars+5)))
	assert.Equal(t, strings.Repeat("é", terminalTitleOwnerChars), gen.calls[len(gen.calls)-1])

	// A cancelled call (the hub closing) writes nothing.
	gen.calls = nil
	cancelled := phoneTitleSession(t, d, "claude", "auto")
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, name(cctx, cancelled, "Fix it"), context.Canceled)
	_, source = phoneTitleOf(t, d, cancelled)
	assert.Equal(t, "auto", source)

	gen.err = errors.New("model down")
	failed := phoneTitleSession(t, d, "claude", "auto")
	require.Error(t, name(ctx, failed, "Fix it"))
	_, source = phoneTitleOf(t, d, failed)
	assert.Equal(t, "auto", source)
}
