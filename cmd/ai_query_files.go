package cmd

import (
	"encoding/json"

	"watchtower/internal/ai"
	"watchtower/internal/chat"
)

// handTurnFiles hands a persisted turn's files to the query's provider the
// way it takes them, and returns the message to send and a release for the
// temp files it wrote. Claude gets content blocks on its stream-json input
// line; a provider that takes images by file (codex --image) gets 0600 temp
// copies; text-like files are inlined ahead of the message; any other file
// is a *chat.AttachmentError, before the provider runs. A routed query
// hands them to each attempt's leaf (toolRouteProvider.Query). Paths and
// bytes never reach argv (CHAT-04).
func handTurnFiles(q ai.Provider, message string, files []chat.Attachment) (string, func(), error) {
	noop := func() {}
	if len(files) == 0 {
		return message, noop, nil
	}
	switch c := q.(type) {
	case sandboxlessQuerier:
		return handTurnFiles(c.Provider, message, files)
	case toolsDroppedLeaf:
		return handTurnFiles(c.Provider, message, files)
	case *toolRouteProvider:
		c.files = files
		return message, noop, nil
	case interface{ SetUserBlocks([]json.RawMessage) }:
		blocks, err := chat.BuildContentBlocks(files)
		if err != nil {
			return "", noop, err
		}
		c.SetUserBlocks(blocks)
		return message, noop, nil
	}
	iq, takesImages := q.(interface{ SetImages([]string) })
	text, images, err := chat.TurnAttachments(message, files, chat.AttachmentCaps{Images: takesImages})
	if err != nil {
		return "", noop, err
	}
	if len(images) == 0 {
		return text, noop, nil
	}
	paths, release, err := chat.WriteTurnImages(images)
	if err != nil {
		return "", noop, err
	}
	iq.SetImages(paths)
	return text, release, nil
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
