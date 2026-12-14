package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"watchtower/internal/ai"
	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
)

// blocksTaker is a provider that takes a message's files as content blocks
// (claude: images, PDFs and text files).
type blocksTaker interface{ SetUserBlocks([]json.RawMessage) }

// imagesTaker is a provider that takes images by file (codex --image).
type imagesTaker interface{ SetImages([]string) }

// filesLeaf is the provider a turn's files go to: q without the wrappers
// that only change its tools or its sandbox.
func filesLeaf(q ai.Provider) ai.Provider {
	for {
		switch c := q.(type) {
		case sandboxlessQuerier:
			q = c.Provider
		case toolsDroppedLeaf:
			q = c.Provider
		default:
			return q
		}
	}
}

// turnFilesPlan is how a leaf takes a turn's files: content blocks (the
// message unchanged), or the message with text files inlined and the images
// to hand by file.
type turnFilesPlan struct {
	message string
	blocks  []json.RawMessage
	images  []chat.TurnImage
}

// planTurnFiles is the one rule of what leaf takes: a blocksTaker gets every
// file BuildContentBlocks accepts; any other leaf gets text files inline and
// images only when it is an imagesTaker (chat.TurnAttachments). A file the
// leaf cannot take is a *chat.AttachmentError. It reads the files and
// changes nothing, so the precheck (checkTurnFiles) and the handoff
// (handTurnFiles) cannot drift apart.
func planTurnFiles(leaf ai.Provider, message string, files []chat.Attachment) (turnFilesPlan, error) {
	if _, ok := leaf.(blocksTaker); ok {
		blocks, err := chat.BuildContentBlocks(files)
		return turnFilesPlan{message: message, blocks: blocks}, err
	}
	_, takesImages := leaf.(imagesTaker)
	text, images, err := chat.TurnAttachments(message, files, chat.AttachmentCaps{Images: takesImages})
	return turnFilesPlan{message: text, images: images}, err
}

// checkTurnFiles refuses, before anything is written, files q cannot take
// (planTurnFiles). A routed query picks its leaf per attempt, so its files
// are checked by that attempt (handTurnFiles in toolRouteProvider.Query) and
// a leaf that cannot take one fails the turn, by design (spec G3).
func checkTurnFiles(q ai.Provider, files []chat.Attachment) error {
	if len(files) == 0 {
		return nil
	}
	leaf := filesLeaf(q)
	if _, routed := leaf.(*toolRouteProvider); routed {
		return nil
	}
	_, err := planTurnFiles(leaf, "", files)
	return err
}

// pendingQueryFiles is precheckQueryFiles' read of the pending rows; a test
// discards a file right after it.
var pendingQueryFiles = chatstore.PendingAttachments

// editedQueryFiles reads the files an edit sends again (a var so a test can
// run a delete between this read and the check).
var editedQueryFiles = chatstore.MessageAttachments

// precheckQueryFiles reads the --attachment ids' pending rows read-only and
// checks them against q, before the turn is written: a file that is no
// pending file of the chat is the attachment_missing refusal, a file q
// cannot take the attachment_unsupported one (nothing written either way).
// An edit sends the edited message's files again, so they are checked with
// the new ones (#3014 D4b).
func precheckQueryFiles(ctx context.Context, dbPath string, q ai.Provider) error {
	if len(aiFlagAttachments) == 0 && aiFlagEdit == 0 {
		return nil
	}
	database, err := db.Open(dbPath)
	if err != nil {
		return fmt.Errorf("--attachment: opening the database: %w", err)
	}
	defer func() { _ = database.Close() }()
	// A file named twice is sent once (chatstore.UniqueIDs), so it counts
	// once against the turn's size cap.
	ids := chatstore.UniqueIDs(aiFlagAttachments)
	var files []chat.Attachment
	if len(ids) > 0 {
		if files, err = pendingQueryFiles(ctx, database, aiFlagConversation, ids); err != nil {
			return composeNotFound(err)
		}
	}
	if aiFlagEdit != 0 {
		resent, err := editedQueryFiles(ctx, database, aiFlagConversation, aiFlagEdit)
		if err != nil {
			return fmt.Errorf("--edit: %w", err)
		}
		files = append(resent, files...)
	}
	if err := checkTurnFiles(q, files); err != nil {
		// A discard between the read and the check removes the row and its
		// file: the file is then gone, not unsupported. So does a delete of
		// the chat (its files go with it): not_found, as the start would
		// answer.
		// A failed lookup decides nothing: its error is returned, never
		// a refusal.
		ok, lookupErr := chatstore.New(database, db.ChatLeaseDesktop, "").ConversationAttachable(ctx, aiFlagConversation)
		if lookupErr != nil {
			return fmt.Errorf("--attachment: rechecking the chat: %w", lookupErr)
		}
		if !ok {
			return composeNotFound(chatstore.ErrConversationGone)
		}
		if len(ids) > 0 {
			_, again := chatstore.PendingAttachments(ctx, database, aiFlagConversation, ids)
			if errors.Is(again, chatstore.ErrAttachmentMissing) {
				return composeNotFound(again)
			}
			if again != nil {
				return fmt.Errorf("--attachment: rechecking the files: %w", again)
			}
		}
		var refused *chat.AttachmentError
		if errors.As(err, &refused) {
			return &composeRefusal{chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeAttachmentUnsupported,
				Reason: chat.ReasonAttachmentUnsupported, Message: refused.Error()}}
		}
		return fmt.Errorf("--attachment: %w", err)
	}
	return nil
}

// handTurnFiles hands a persisted turn's files to the query's provider the
// way it takes them (planTurnFiles), and returns the message to send and a
// release for the temp files it wrote. Claude gets content blocks on its
// stream-json input line; a provider that takes images by file (codex
// --image) gets 0600 temp copies; text-like files are inlined ahead of the
// message; any other file is a *chat.AttachmentError, before the provider
// runs. A routed query hands them to each attempt's leaf
// (toolRouteProvider.Query). Paths and bytes never reach argv (CHAT-04).
func handTurnFiles(q ai.Provider, message string, files []chat.Attachment) (string, func(), error) {
	noop := func() {}
	if len(files) == 0 {
		return message, noop, nil
	}
	leaf := filesLeaf(q)
	if route, ok := leaf.(*toolRouteProvider); ok {
		route.files = files
		return message, noop, nil
	}
	plan, err := planTurnFiles(leaf, message, files)
	if err != nil {
		return "", noop, err
	}
	if b, ok := leaf.(blocksTaker); ok {
		b.SetUserBlocks(plan.blocks)
		return plan.message, noop, nil
	}
	if len(plan.images) == 0 {
		return plan.message, noop, nil
	}
	paths, release, err := chat.WriteTurnImages(plan.images)
	if err != nil {
		return "", noop, err
	}
	leaf.(imagesTaker).SetImages(paths)
	return plan.message, release, nil
}

// turnStream starts the turn's query with its files handed to the provider
// (handTurnFiles); a file the provider cannot take fails the stream, not the
// command. release removes the files' temp copies once the stream is drained.
func turnStream(ctx context.Context, q ai.Provider, systemPrompt, prompt, sessionID string, files []chat.Attachment) (<-chan ai.StreamChunk, <-chan error, <-chan string, func()) {
	prompt, release, err := handTurnFiles(q, prompt, files)
	if err != nil {
		text, errs, ids := failedStream(err)
		return text, errs, ids, release
	}
	text, errs, ids := queryStream(ctx, q, systemPrompt, prompt, sessionID)
	return text, errs, ids, release
}

// failedStream is a query stream that only fails with err.
func failedStream(err error) (<-chan ai.StreamChunk, <-chan error, <-chan string) {
	text, errs, ids := make(chan ai.StreamChunk), make(chan error, 1), make(chan string)
	close(text)
	close(ids)
	errs <- err
	close(errs)
	return text, errs, ids
}
