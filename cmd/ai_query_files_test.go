package cmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/chat"
	"watchtower/internal/db"
	"watchtower/internal/inboxtune"
)

// onePixelPNG is a valid 1×1 PNG.
var onePixelPNG = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00,
	0x0d, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82}

// turnFile writes name with data into a temp dir and returns it as a
// turn's attachment.
func turnFile(t *testing.T, name, mime string, data []byte) chat.Attachment {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return chat.Attachment{Path: path, Mime: mime, Name: name}
}

// plainLeaf is a provider with no file input at all (runtime B).
type plainLeaf struct{}

func (plainLeaf) Query(context.Context, string, string, string) (<-chan ai.StreamChunk, <-chan error, <-chan string) {
	return failedStream(nil)
}
func (plainLeaf) QuerySync(context.Context, string, string, string) (string, *ai.Usage, error) {
	return "", nil, nil
}

// blocksLeaf takes content blocks (claude).
type blocksLeaf struct {
	plainLeaf
	blocks []json.RawMessage
}

func (b *blocksLeaf) SetUserBlocks(blocks []json.RawMessage) { b.blocks = blocks }

// imagesLeaf takes images by file (codex --image).
type imagesLeaf struct {
	plainLeaf
	paths []string
}

func (i *imagesLeaf) SetImages(paths []string) { i.paths = paths }

func TestHandTurnFiles_ClaudeGetsBlocksAndTheMessageUnchanged(t *testing.T) {
	leaf := &blocksLeaf{}
	img := turnFile(t, "shot.png", "image/png", onePixelPNG)
	msg, release, err := handTurnFiles(sandboxlessQuerier{leaf}, "look", []chat.Attachment{img})
	require.NoError(t, err)
	defer release()
	assert.Equal(t, "look", msg, "the text block is the message itself")
	require.Len(t, leaf.blocks, 1)
	assert.Contains(t, string(leaf.blocks[0]), `"type":"image"`)
	assert.NotContains(t, msg, img.Path, "no path reaches the prompt")
}

func TestHandTurnFiles_CodexGetsTempImagesThatAreReleased(t *testing.T) {
	leaf := &imagesLeaf{}
	img := turnFile(t, "shot.png", "image/png", onePixelPNG)
	txt := turnFile(t, "notes.txt", "text/plain", []byte("hello notes"))
	msg, release, err := handTurnFiles(toolsDroppedLeaf{leaf}, "look", []chat.Attachment{img, txt})
	require.NoError(t, err)
	require.Len(t, leaf.paths, 1)
	assert.NotEqual(t, img.Path, leaf.paths[0], "a temp copy, not the stored file")
	info, err := os.Stat(leaf.paths[0])
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	assert.Contains(t, msg, "hello notes", "a text file is inlined ahead of the message")
	release()
	_, err = os.Stat(leaf.paths[0])
	assert.ErrorIs(t, err, os.ErrNotExist, "the temp copy is removed after the turn")
	_, err = os.Stat(img.Path)
	assert.NoError(t, err, "the stored file stays")
}

// TestToolRoute_LeafWithoutImagesRefusesTheTurn: a routed attempt whose
// leaf has no image input refuses the turn with the reason, never drops the
// file, and the refusal is attachment_unsupported (not retried as is).
func TestToolRoute_LeafWithoutImagesRefusesTheTurn(t *testing.T) {
	img := turnFile(t, "shot.png", "image/png", onePixelPNG)
	_, release, err := handTurnFiles(plainLeaf{}, "look", []chat.Attachment{img})
	release()
	var refused *chat.AttachmentError
	require.ErrorAs(t, err, &refused)
	code, _, retry := queryErrorClass(err)
	assert.Equal(t, chat.CodeAttachmentUnsupported, code)
	assert.False(t, retry)

	// A routed provider keeps the files for its attempts' leaves.
	route := &toolRouteProvider{}
	msg, release, err := handTurnFiles(route, "look", []chat.Attachment{img})
	require.NoError(t, err)
	release()
	assert.Equal(t, "look", msg)
	assert.Equal(t, []chat.Attachment{img}, route.files)
}

func TestHandTurnFiles_NoFilesLeavesTheProviderAlone(t *testing.T) {
	leaf := &blocksLeaf{}
	msg, release, err := handTurnFiles(leaf, "plain", nil)
	require.NoError(t, err)
	release()
	assert.Equal(t, "plain", msg)
	assert.Nil(t, leaf.blocks)
}

// TestAIQuery_AttachmentFlagNeedsAPersistedTurn: --attachment rides only a
// persisted turn, a Watchman goal's, and its argv carries ids only
// (CHAT-04). The project console is gone (#3058).
func TestAIQuery_AttachmentFlagNeedsAPersistedTurn(t *testing.T) {
	cases := []struct {
		argv []string
		want string
	}{
		{[]string{"--attachment", "7"}, "--attachment needs --persist"},
		{[]string{"--persist", "--events", "v2", "--conversation", "3", "--turn", "t1", "--compose", "watchman_goal", "--attachment", "7", "--attachment", "8"}, ""},
	}
	for _, c := range cases {
		t.Run(c.want+strings.Join(c.argv, " "), func(t *testing.T) {
			resetAIQueryFlags(t)
			require.NoError(t, aiQueryCmd.ParseFlags(c.argv))
			err := checkQueryPersist()
			if c.want == "" {
				require.NoError(t, err)
				assert.Equal(t, []int64{7, 8}, aiFlagAttachments)
				return
			}
			require.ErrorContains(t, err, c.want)
		})
	}
}

// TestChat04_AIQueryAttachmentArgvCarriesIdsOnly: `ai query --attachment`
// takes row ids only (CHAT-04: a file's name, path or bytes never ride
// argv); a name or a path is refused by the flag parser itself.
func TestChat04_AIQueryAttachmentArgvCarriesIdsOnly(t *testing.T) {
	// The argv check holds whatever --compose names, the retired console's
	// (#3058, refused later as gone) included; subtests run first:
	// resetAIQueryFlags resets in its cleanup, after the subtests.
	t.Run("console", func(t *testing.T) {
		resetAIQueryFlags(t)
		require.NoError(t, aiQueryCmd.ParseFlags([]string{"--persist", "--events", "v2", "--conversation", "3", "--turn", "t1",
			"--compose", "orchestrator", "--attachment", "4", "--attachment", "5"}))
		require.NoError(t, checkQueryPersist())
		assert.Equal(t, []int64{4, 5}, aiFlagAttachments)
	})
	t.Run("console name", func(t *testing.T) {
		resetAIQueryFlags(t)
		assert.Error(t, aiQueryCmd.ParseFlags([]string{"--compose", "orchestrator", "--attachment", "shot.png"}))
	})
	resetAIQueryFlags(t)
	assert.Equal(t, "int64Slice", aiQueryCmd.Flags().Lookup("attachment").Value.Type())
	require.NoError(t, aiQueryCmd.ParseFlags([]string{"--attachment", "4", "--attachment", "5"}))
	assert.Equal(t, []int64{4, 5}, aiFlagAttachments)
	for _, bad := range []string{"shot.png", "./shot.png", "4,shot.png", "0x4z"} {
		resetAIQueryFlags(t)
		assert.Error(t, aiQueryCmd.ParseFlags([]string{"--attachment", bad}), bad)
	}
}

// TestQueryInput_EmptyPromptNeedsFiles: an empty prompt is refused as
// before unless the query persists a Watchman message that sends files
// (#3014 B2), or is a persisted Retry of a chat that takes files (its
// rerun message's files are checked in the start transaction).
func TestQueryInput_EmptyPromptNeedsFiles(t *testing.T) {
	t.Cleanup(func() {
		aiFlagPromptStdin, aiFlagPersist, aiFlagAttachments, aiFlagCompose = false, false, nil, ""
		aiQueryOwnerText, aiQueryRetryWithoutText = nil, false
	})
	files := `{"prompt":"","owner_text":""}`
	retry := `{"prompt":""}`

	_, _, err := queryInput(nil, strings.NewReader(""))
	assert.ErrorContains(t, err, "a prompt is required", "no prompt and no --prompt-stdin")

	aiFlagPromptStdin = true
	for name, set := range map[string]func(){
		"no --persist": func() {
			aiFlagPersist, aiFlagAttachments, aiFlagCompose = false, []int64{7}, db.WatchmanGoalContextType
		},
		"no --attachment":          func() { aiFlagPersist, aiFlagAttachments, aiFlagCompose = true, nil, db.WatchmanGoalContextType },
		"retry of a fileless chat": func() { aiFlagPersist, aiFlagAttachments, aiFlagCompose = true, nil, inboxtune.ContextType },
		"retry outside compose":    func() { aiFlagPersist, aiFlagAttachments, aiFlagCompose = true, nil, "" },
		"owner text with files": func() {
			aiFlagPersist, aiFlagAttachments, aiFlagCompose = true, []int64{7}, db.WatchmanGoalContextType
		},
	} {
		set()
		in := files
		switch {
		case strings.HasPrefix(name, "retry"):
			in = retry
		case name == "owner text with files":
			// The owner wrote text: an empty prompt lost it on the way.
			in = `{"prompt":"","owner_text":"look at this"}`
		}
		_, _, err := queryInput(nil, strings.NewReader(in))
		assert.ErrorContains(t, err, "the query has no prompt", name)
	}

	aiFlagPersist, aiFlagAttachments, aiFlagCompose = true, []int64{7}, db.WatchmanGoalContextType
	prompt, _, err := queryInput(nil, strings.NewReader(files))
	require.NoError(t, err, "files only")
	assert.Empty(t, prompt)
	require.NotNil(t, aiQueryOwnerText)
	assert.Empty(t, *aiQueryOwnerText)
	assert.False(t, aiQueryRetryWithoutText, "a new message is no Retry")
	_, _, err = queryInput(nil, strings.NewReader(`{"prompt":"","owner_text":" \n "}`))
	require.NoError(t, err, "files only, the owner's text blank")
	_, _, err = queryInput(nil, strings.NewReader(retry))
	assert.Error(t, err, "a Retry sends no new files")

	aiFlagAttachments, aiFlagCompose = nil, db.WatchmanGoalContextType
	_, _, err = queryInput(nil, strings.NewReader(retry))
	require.NoError(t, err, "a Retry of the goal chat with no text")
	assert.True(t, aiQueryRetryWithoutText)
	_, _, err = queryInput(nil, strings.NewReader(`{"prompt":"hi"}`))
	require.NoError(t, err)
	assert.False(t, aiQueryRetryWithoutText, "a Retry with text")

	// The project console was removed (#3058): its chat takes no files, so
	// a Retry with no text is a lost prompt there.
	aiFlagCompose = db.OrchestratorContextType
	_, _, err = queryInput(nil, strings.NewReader(retry))
	assert.ErrorContains(t, err, "the query has no prompt")
}
