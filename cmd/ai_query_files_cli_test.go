package cmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
)

// `ai query --persist --compose watchman_goal --attachment <id>` through the
// real CLI entry (#3001): the owner's pending files reach the provider the
// way it takes them, and a file it cannot take is refused before anything
// is written.

// onePagePDF is enough of a PDF for the sniffer (application/pdf).
var onePagePDF = []byte("%PDF-1.4\n1 0 obj << /Type /Catalog >> endobj\ntrailer << /Root 1 0 R >>\n%%EOF\n")

// pendingFile stores data as a pending file of the env's chat, in the
// workspace's chat_files folder, and returns its id and stored path.
func (e *composeEnv) pendingFile(t *testing.T, name string, kind chatstore.AttachmentKind, data []byte) (int64, string) {
	t.Helper()
	id, err := chatstore.SaveAttachment(context.Background(), e.d, filepath.Join(e.dir, chatstore.FilesDirName), e.conv, name, kind, data, 1)
	require.NoError(t, err)
	var path string
	require.NoError(t, e.d.QueryRow(`SELECT path FROM chat_attachments WHERE id = ?`, id).Scan(&path))
	return id, path
}

// pendingCount is how many of the env's chat files are still pending.
func (e *composeEnv) pendingCount(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, e.d.QueryRow(`SELECT COUNT(*) FROM chat_attachments WHERE conversation_id = ? AND message_id IS NULL`, e.conv).Scan(&n))
	return n
}

// useProvider points the env's config at provider, run by stub.
func (e *composeEnv) useProvider(t *testing.T, provider, stub string) {
	t.Helper()
	require.NoError(t, os.WriteFile(e.cfg, fmt.Appendf(nil, `active_workspace: test-ws
workspaces:
  test-ws:
    slack_token: "xoxp-test-token"
%s_path: %q
ai:
  provider: %s
`, provider, stub, provider), 0o600))
}

// filesClaudeStub records its argv (one per line) and its one stream-json
// input line into capture, answers, and waits for the end of its input.
func filesClaudeStub(t *testing.T, capture string) string {
	t.Helper()
	script := `#!/bin/sh
printf '%s\n' "$@" > ` + shellQuote(filepath.Join(capture, "argv")) + `
IFS= read -r msg
printf '%s\n' "$msg" >> ` + shellQuote(filepath.Join(capture, "message")) + `
echo '{"type":"system","subtype":"init","session_id":"s"}'
echo '{"type":"assistant","message":{"model":"claude-x","content":[{"type":"text","text":"Seen."}]}}'
echo '{"type":"result","subtype":"success","result":"Seen.","session_id":"s","usage":{"input_tokens":4,"output_tokens":1}}'
cat > /dev/null
`
	path := filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	return path
}

// filesCodexStub records its argv and its stdin prompt into capture, and
// copies each --image=<path> file it got to capture/image-<n> (with the path it
// had in capture/image-paths), then answers.
func filesCodexStub(t *testing.T, capture string) string {
	t.Helper()
	script := `#!/bin/sh
if [ "$1" = --version ]; then echo 'codex-cli 0.166.0'; exit; fi
printf '%s\n' "$@" > ` + shellQuote(filepath.Join(capture, "argv")) + `
n=0
while [ $# -gt 0 ]; do
  case "$1" in --image=*)
    n=$((n+1))
    cp "${1#--image=}" ` + shellQuote(capture) + `/image-$n
    printf '%s\n' "${1#--image=}" >> ` + shellQuote(filepath.Join(capture, "image-paths")) + `
  esac
  shift
done
cat > ` + shellQuote(filepath.Join(capture, "prompt.txt")) + `
echo '{"type":"turn.started"}'
echo '{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"ok"}}'
echo '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'
`
	path := filepath.Join(t.TempDir(), "codex")
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	return path
}

// TestAIQuery_UnsupportedFileRefusedBeforeTheTurn: a PDF for codex (which
// takes images only) is refused attachment_unsupported, with the file's
// name, before anything is written: no chat_messages row, the file still
// pending (the draft keeps it), and codex never ran. A file that is no
// pending file of the chat stays attachment_missing, also with nothing
// written.
func TestAIQuery_UnsupportedFileRefusedBeforeTheTurn(t *testing.T) {
	e, target := newGoalComposeEnv(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	e.useProvider(t, "codex", filesCodexStub(t, e.capture))
	pdf, _ := e.pendingFile(t, "plan.pdf", chatstore.AttachmentKind{Class: "pdf", Mime: "application/pdf"}, onePagePDF)

	text := "read the plan"
	args := e.goalArgs("hub-k1", "--context-type", "watchman_goal", "--context-id", target, "--attachment", fmt.Sprint(pdf))
	evs := runQuery(t, query(t, text, ptr(text), ""), args...)
	ev := refusedBeforeStart(t, e, evs)
	assert.Equal(t, chat.CodeAttachmentUnsupported, ev.Code)
	assert.Equal(t, chat.ReasonAttachmentUnsupported, ev.Reason)
	assert.Contains(t, ev.Message, "plan.pdf")
	assert.False(t, ev.Retryable)
	assert.Equal(t, 1, e.pendingCount(t), "the file stays pending")
	assert.NoFileExists(t, filepath.Join(e.capture, "argv"), "codex never ran")

	args = e.goalArgs("hub-k2", "--context-type", "watchman_goal", "--context-id", target, "--attachment", fmt.Sprint(pdf+100))
	ev = refusedBeforeStart(t, e, runQuery(t, query(t, text, ptr(text), ""), args...))
	assert.Equal(t, chat.ReasonAttachmentMissing, ev.Reason)
}

// noFilesProvider takes neither content blocks nor images: a turn's image
// is a file it cannot take.
type noFilesProvider struct{ ai.Provider }

// TestPrecheckQueryFiles_DiscardedDuringTheCheckIsMissing: the owner
// discards the file between the precheck's read and its check (the row and
// the file go): the refusal is attachment_missing, not
// attachment_unsupported. While the row stays, the same file is
// attachment_unsupported.
func TestPrecheckQueryFiles_DiscardedDuringTheCheckIsMissing(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	img, imgPath := e.pendingFile(t, "shot.png", chatstore.AttachmentKind{Class: "image", Mime: "image/png"}, onePixelPNG)
	saved, savedFiles := aiFlagConversation, aiFlagAttachments
	read := pendingQueryFiles
	t.Cleanup(func() { aiFlagConversation, aiFlagAttachments, pendingQueryFiles = saved, savedFiles, read })
	aiFlagConversation, aiFlagAttachments = e.conv, []int64{img}

	var refusal *composeRefusal
	require.ErrorAs(t, precheckQueryFiles(context.Background(), e.dbPath, noFilesProvider{}), &refusal)
	assert.Equal(t, chat.ReasonAttachmentUnsupported, refusal.event.Reason)

	pendingQueryFiles = func(ctx context.Context, d *db.DB, conv int64, ids []int64) ([]chat.Attachment, error) {
		files, err := read(ctx, d, conv, ids)
		_, delErr := e.d.Exec(`DELETE FROM chat_attachments WHERE id = ?`, img)
		require.NoError(t, delErr)
		require.NoError(t, os.Remove(imgPath))
		return files, err
	}
	require.ErrorAs(t, precheckQueryFiles(context.Background(), e.dbPath, noFilesProvider{}), &refusal)
	assert.Equal(t, chat.ReasonAttachmentMissing, refusal.event.Reason)
}

// blocksProvider takes a turn's files as content blocks, as claude does.
type blocksProvider struct{ ai.Provider }

func (blocksProvider) SetUserBlocks([]json.RawMessage) {}

// TestPrecheckQueryFiles_RepeatedFileCountsOnce: a 12 MiB PDF named twice
// is sent once (16 MiB encoded), so the precheck passes it; counted twice
// it would read 32 MiB against the 30 MiB cap and be refused
// attachment_unsupported (#3014 D4b, codex re-review 3).
func TestPrecheckQueryFiles_RepeatedFileCountsOnce(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	data := append(append([]byte{}, onePagePDF...), bytes.Repeat([]byte{'\n'}, 12<<20)...)
	pdf, _ := e.pendingFile(t, "big.pdf", chatstore.AttachmentKind{Class: "pdf", Mime: "application/pdf"}, data)
	saved, savedFiles := aiFlagConversation, aiFlagAttachments
	t.Cleanup(func() { aiFlagConversation, aiFlagAttachments = saved, savedFiles })
	aiFlagConversation, aiFlagAttachments = e.conv, []int64{pdf, pdf}

	require.NoError(t, precheckQueryFiles(context.Background(), e.dbPath, blocksProvider{}))
}

// TestAIQuery_ClaudeAttachmentBlocksAndArgv: claude gets the owner's image
// and PDF as content blocks on its one stream-json input line, ahead of the
// prompt; its argv names the input format and carries neither the prompt,
// the file's path nor its bytes (CHAT-04). The files are linked to the
// owner row.
func TestAIQuery_ClaudeAttachmentBlocksAndArgv(t *testing.T) {
	e, target := newGoalComposeEnv(t)
	e.useProvider(t, "claude", filesClaudeStub(t, e.capture))
	img, imgPath := e.pendingFile(t, "shot.png", chatstore.AttachmentKind{Class: "image", Mime: "image/png"}, onePixelPNG)
	pdf, pdfPath := e.pendingFile(t, "plan.pdf", chatstore.AttachmentKind{Class: "pdf", Mime: "application/pdf"}, onePagePDF)

	text := "what is on these"
	args := e.goalArgs("hub-k1", "--context-type", "watchman_goal", "--context-id", target,
		"--attachment", fmt.Sprint(img), "--attachment", fmt.Sprint(pdf))
	evs := runQuery(t, query(t, text, ptr(text), ""), args...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	assert.Zero(t, e.pendingCount(t))
	var linked int
	require.NoError(t, e.d.QueryRow(`SELECT COUNT(*) FROM chat_attachments WHERE message_id = ?`, started.OwnerMessageID).Scan(&linked))
	assert.Equal(t, 2, linked)

	argv := e.captured(t, "argv")
	assert.Contains(t, argv, "--input-format\nstream-json")
	for _, leak := range []string{text, imgPath, pdfPath, "shot.png", base64.StdEncoding.EncodeToString(onePixelPNG)[:16]} {
		assert.NotContains(t, argv, leak, "CHAT-04: nothing of the message or its files on argv")
	}
	content := streamUserContent(t, e.captured(t, "message"))
	require.Len(t, content, 3)
	assert.Equal(t, []string{"image", "document", "text"}, []string{content[0]["type"].(string), content[1]["type"].(string), content[2]["type"].(string)})
	assert.Contains(t, content[2]["text"], text)
}

// TestAIQuery_ConsoleAttachmentBlocksAndArgv: a project console turn binds
// its --attachment files to the owner row and hands them to claude as blocks
// of the stream-json input line, the way a goal turn does (#3014 A1);
// nothing of the message or its files rides argv (CHAT-04).
func TestAIQuery_ConsoleAttachmentBlocksAndArgv(t *testing.T) {
	e := newOrchestratorComposeEnv(t, "")
	e.useProvider(t, "claude", filesClaudeStub(t, e.capture))
	img, imgPath := e.pendingFile(t, "shot.png", chatstore.AttachmentKind{Class: "image", Mime: "image/png"}, onePixelPNG)
	pdf, pdfPath := e.pendingFile(t, "plan.pdf", chatstore.AttachmentKind{Class: "pdf", Mime: "application/pdf"}, onePagePDF)

	text := "what is on these"
	args := e.orchestratorArgs("mac-k1", "--attachment", fmt.Sprint(img), "--attachment", fmt.Sprint(pdf))
	evs := runQuery(t, query(t, text, ptr(text), ""), args...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	assert.Zero(t, e.pendingCount(t))
	var linked int
	require.NoError(t, e.d.QueryRow(`SELECT COUNT(*) FROM chat_attachments WHERE message_id = ?`, started.OwnerMessageID).Scan(&linked))
	assert.Equal(t, 2, linked)

	argv := e.captured(t, "argv")
	assert.Contains(t, argv, "--input-format\nstream-json")
	for _, leak := range []string{text, imgPath, pdfPath, "shot.png", base64.StdEncoding.EncodeToString(onePixelPNG)[:16]} {
		assert.NotContains(t, argv, leak, "CHAT-04: nothing of the message or its files on argv")
	}
	content := streamUserContent(t, e.captured(t, "message"))
	require.Len(t, content, 3)
	assert.Equal(t, []string{"image", "document", "text"}, []string{content[0]["type"].(string), content[1]["type"].(string), content[2]["type"].(string)})
	assert.Contains(t, content[2]["text"], text)
}

// TestAIQuery_CodexAttachmentImages: codex gets the owner's image as an
// --image temp copy (not the stored file), removed after the turn, and a
// text file inlined ahead of the prompt; neither the stored path nor the
// text rides argv.
func TestAIQuery_CodexAttachmentImages(t *testing.T) {
	e, target := newGoalComposeEnv(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	e.useProvider(t, "codex", filesCodexStub(t, e.capture))
	img, imgPath := e.pendingFile(t, "shot.png", chatstore.AttachmentKind{Class: "image", Mime: "image/png"}, onePixelPNG)
	txt, _ := e.pendingFile(t, "notes.txt", chatstore.AttachmentKind{Class: "text", Mime: "text/plain"}, []byte("hello notes"))

	text := "look at it"
	args := e.goalArgs("hub-k1", "--context-type", "watchman_goal", "--context-id", target,
		"--attachment", fmt.Sprint(img), "--attachment", fmt.Sprint(txt))
	evs := runQuery(t, query(t, text, ptr(text), ""), args...)
	_, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)

	paths := strings.Fields(e.captured(t, "image-paths"))
	require.Len(t, paths, 1)
	assert.NotEqual(t, imgPath, paths[0], "a temp copy, not the stored file")
	assert.NoFileExists(t, paths[0], "the temp copy is removed after the turn")
	assert.FileExists(t, imgPath, "the stored file stays")
	assert.Equal(t, string(onePixelPNG), e.captured(t, "image-1"))
	assert.Contains(t, e.captured(t, "prompt.txt"), "hello notes")
	argv := e.captured(t, "argv")
	assert.NotContains(t, argv, imgPath)
	assert.NotContains(t, argv, "hello notes")
}

// TestQueryPersist_RetryReReadsAttachments: a Retry of a Watchman turn
// (no owner text, no --attachment) resends the newest owner message's
// files, read again by its message id, as blocks of the same input line.
func TestQueryPersist_RetryReReadsAttachments(t *testing.T) {
	e, target := newGoalComposeEnv(t)
	e.useProvider(t, "claude", filesClaudeStub(t, e.capture))
	img, _ := e.pendingFile(t, "shot.png", chatstore.AttachmentKind{Class: "image", Mime: "image/png"}, onePixelPNG)
	text := "what is on it"
	ctxArgs := []string{"--context-type", "watchman_goal", "--context-id", target}
	evs := runQuery(t, query(t, text, ptr(text), ""), e.goalArgs("hub-k1", append(ctxArgs, "--attachment", fmt.Sprint(img))...)...)
	_, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	require.NoError(t, os.Remove(filepath.Join(e.capture, "message")))

	evs = runQuery(t, query(t, text, nil, ""), e.goalArgs("hub-k2", ctxArgs...)...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	assert.Zero(t, started.OwnerMessageID, "a Retry writes no owner row")
	content := streamUserContent(t, e.captured(t, "message"))
	require.Len(t, content, 2)
	assert.Equal(t, "image", content[0]["type"])
}

// streamUserContent is the content of a stream-json user input line.
func streamUserContent(t *testing.T, line string) []map[string]any {
	t.Helper()
	var msg struct {
		Type    string `json:"type"`
		Message struct {
			Content []map[string]any `json:"content"`
		} `json:"message"`
	}
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(line)), &msg), line)
	require.Equal(t, "user", msg.Type)
	return msg.Message.Content
}

// TestAIQuery_FilesOnlyTurnClaudeAndCodex: a Watchman message of files only
// (no text, #3014 B2) starts a turn whose owner row has no text and its
// files. claude gets the files as blocks and no blank text block; codex gets
// the image as --image and a text file inlined into the prompt, and a turn
// of a text file only still carries that file (no --image, no empty prompt).
func TestAIQuery_FilesOnlyTurnClaudeAndCodex(t *testing.T) {
	ownerRow := func(t *testing.T, e *composeEnv, owner int64) (text string, files int) {
		t.Helper()
		require.NoError(t, e.d.QueryRow(`SELECT text, (SELECT COUNT(*) FROM chat_attachments WHERE message_id = m.id)
			FROM chat_messages m WHERE id = ?`, owner).Scan(&text, &files))
		return text, files
	}
	png := chatstore.AttachmentKind{Class: "image", Mime: "image/png"}
	md := chatstore.AttachmentKind{Class: "text", Mime: "text/markdown"}

	t.Run("claude", func(t *testing.T) {
		e, target := newGoalComposeEnv(t)
		e.useProvider(t, "claude", filesClaudeStub(t, e.capture))
		img, _ := e.pendingFile(t, "shot.png", png, onePixelPNG)
		evs := runQuery(t, query(t, "", ptr(""), ""), e.goalArgs("hub-k1", "--context-type", "watchman_goal",
			"--context-id", target, "--attachment", fmt.Sprint(img))...)
		started, ok := firstOf(evs, chat.EventStarted)
		require.True(t, ok, "%+v", evs)
		text, files := ownerRow(t, e, started.OwnerMessageID)
		assert.Empty(t, text)
		assert.Equal(t, 1, files)
		content := streamUserContent(t, e.captured(t, "message"))
		require.NotEmpty(t, content)
		assert.Equal(t, "image", content[0]["type"])
		for _, block := range content[1:] {
			if block["type"] == "text" {
				assert.NotEmpty(t, strings.TrimSpace(block["text"].(string)), "no blank text block")
			}
		}
	})

	t.Run("codex image and text file", func(t *testing.T) {
		e := newOrchestratorComposeEnv(t, "")
		t.Setenv("CODEX_HOME", t.TempDir())
		e.useProvider(t, "codex", filesCodexStub(t, e.capture))
		img, _ := e.pendingFile(t, "shot.png", png, onePixelPNG)
		note, _ := e.pendingFile(t, "notes.md", md, []byte("# hello notes"))
		evs := runQuery(t, query(t, "", ptr(""), ""), e.orchestratorArgs("mac-k1",
			"--attachment", fmt.Sprint(img), "--attachment", fmt.Sprint(note))...)
		started, ok := firstOf(evs, chat.EventStarted)
		require.True(t, ok, "%+v", evs)
		text, files := ownerRow(t, e, started.OwnerMessageID)
		assert.Empty(t, text)
		assert.Equal(t, 2, files)
		assert.Len(t, strings.Fields(e.captured(t, "image-paths")), 1)
		assert.Contains(t, e.captured(t, "prompt.txt"), "# hello notes")
		assert.NotContains(t, e.captured(t, "argv"), "hello notes")
	})

	t.Run("codex text file only", func(t *testing.T) {
		e, target := newGoalComposeEnv(t)
		t.Setenv("CODEX_HOME", t.TempDir())
		e.useProvider(t, "codex", filesCodexStub(t, e.capture))
		note, _ := e.pendingFile(t, "notes.md", md, []byte("# hello notes"))
		evs := runQuery(t, query(t, "", ptr(""), ""), e.goalArgs("hub-k1", "--context-type", "watchman_goal",
			"--context-id", target, "--attachment", fmt.Sprint(note))...)
		_, ok := firstOf(evs, chat.EventStarted)
		require.True(t, ok, "%+v", evs)
		assert.NoFileExists(t, filepath.Join(e.capture, "image-paths"), "no --image")
		assert.NotContains(t, e.captured(t, "argv"), "--image")
		assert.Contains(t, e.captured(t, "prompt.txt"), "# hello notes", "the turn carries the file")
	})
}

// TestQueryCompose_RetryOfAFileOnlyTurnResendsTheFiles: a Retry of a
// Watchman message of files only sends no text (an empty prompt) and
// resends the rerun message's files (#3014 A1); a Retry of a message left
// with neither text nor files is refused and writes nothing.
func TestQueryCompose_RetryOfAFileOnlyTurnResendsTheFiles(t *testing.T) {
	png := chatstore.AttachmentKind{Class: "image", Mime: "image/png"}
	// args are a kind's ai query arguments for a turn key.
	kinds := map[string]func(t *testing.T) (*composeEnv, func(key string, extra ...string) []string){
		"goal": func(t *testing.T) (*composeEnv, func(string, ...string) []string) {
			e, target := newGoalComposeEnv(t)
			return e, func(key string, extra ...string) []string {
				return e.goalArgs(key, append([]string{"--context-type", "watchman_goal", "--context-id", target}, extra...)...)
			}
		},
		"console": func(t *testing.T) (*composeEnv, func(string, ...string) []string) {
			e := newOrchestratorComposeEnv(t, "")
			return e, e.orchestratorArgs
		},
	}
	for name, setup := range kinds {
		t.Run(name, func(t *testing.T) {
			e, args := setup(t)
			e.useProvider(t, "claude", filesClaudeStub(t, e.capture))
			img, _ := e.pendingFile(t, "shot.png", png, onePixelPNG)
			first, ok := firstOf(runQuery(t, query(t, "", ptr(""), ""), args("k1", "--attachment", fmt.Sprint(img))...), chat.EventStarted)
			require.True(t, ok)
			require.NoError(t, os.Remove(filepath.Join(e.capture, "message")))

			evs := runQuery(t, query(t, "", nil, ""), args("k2", "--expect-reply", fmt.Sprint(first.AssistantMessageID))...)
			retry, ok := firstOf(evs, chat.EventStarted)
			require.True(t, ok, "%+v", evs)
			assert.Zero(t, retry.OwnerMessageID, "a Retry writes no owner row")
			content := streamUserContent(t, e.captured(t, "message"))
			require.NotEmpty(t, content)
			assert.Equal(t, "image", content[0]["type"], "the file is sent again")

			// refusedRetry: a Retry with no text of the newest turn is refused
			// with want, writes nothing and copies no console turn row.
			refusedRetry := func(key string, reply int64, want string) {
				t.Helper()
				rows := rowCount(t, e.d, e.conv)
				var turns int
				require.NoError(t, e.d.QueryRow(`SELECT COUNT(*) FROM orchestrator_turns`).Scan(&turns))
				evs := runQuery(t, query(t, "", nil, ""), args(key, "--expect-reply", fmt.Sprint(reply))...)
				assert.NotContains(t, eventTypes(evs), chat.EventStarted, key)
				errEv, ok := firstOf(evs, chat.EventError)
				require.True(t, ok, "%+v", evs)
				assert.Equal(t, want, errEv.Message, key)
				assert.False(t, errEv.Retryable, key)
				assert.Equal(t, rows, rowCount(t, e.d, e.conv), "%s: nothing is written", key)
				var after int
				require.NoError(t, e.d.QueryRow(`SELECT COUNT(*) FROM orchestrator_turns`).Scan(&after))
				assert.Equal(t, turns, after, "%s: no turn row is copied", key)
			}

			// The message's file is gone: nothing is left to send again.
			_, err := e.d.Exec(`UPDATE chat_attachments SET message_id = NULL WHERE id = ?`, img)
			require.NoError(t, err)
			refusedRetry("k3", retry.AssistantMessageID, nothingToResendMessage)

			// A message with text and files: a Retry with no text would send
			// the files without the owner's words.
			img2, _ := e.pendingFile(t, "two.png", png, onePixelPNG)
			worded, ok := firstOf(runQuery(t, query(t, "look", ptr("look"), ""), args("k4", "--attachment", fmt.Sprint(img2))...), chat.EventStarted)
			require.True(t, ok)
			refusedRetry("k5", worded.AssistantMessageID, retryTextMissingMessage)

			// A message of text only: the same.
			textOnly, ok := firstOf(runQuery(t, query(t, "hi", ptr("hi"), ""), args("k6")...), chat.EventStarted)
			require.True(t, ok)
			refusedRetry("k7", textOnly.AssistantMessageID, retryTextMissingMessage)
		})
	}
}
