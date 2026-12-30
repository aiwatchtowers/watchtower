package sessionfeed

import (
	"context"
	"errors"
	"fmt"
	"io"

	"watchtower/internal/rollout"
)

// errCompressed is a compressed rollout that does not decode.
var errCompressed = errors.New("the compressed transcript could not be read")

// ReadMain is what the records of one conversation say, from its start, with
// no reader of its sub-agents: a task notification has no result, and a marker
// no status. It opens only c's own transcript. A conversation with no file yet
// has no entries; a compressed rollout that cannot be read (corrupt, or too
// large) is an error here, where a feed only counts it. The read ends with ctx.
func ReadMain(ctx context.Context, c Conversation) ([]Entry, error) {
	c.MainOnly = true
	res, err := readConversation(ctx, c, nil)
	if err != nil || res == nil {
		return nil, err
	}
	switch {
	case res.Unknown[unreadZstd] > 0:
		return nil, errCompressed
	case res.Unknown[tooLargeZstd] > 0:
		return nil, fmt.Errorf("reading the main thread: %w", rollout.ErrTooLarge)
	}
	return res.Entries, nil
}

// ctxReader is r until ctx is done: the next read is then ctx's error. It
// cannot end a read that is already waiting for the disk.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
