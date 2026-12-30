package sessionfeed

import (
	"context"
	"io"
)

// ReadMain is what the records of one conversation say, from its start, with
// no reader of its sub-agents: a task notification has no result, and a marker
// no status. It opens only c's own transcript. A conversation with no file yet
// has no entries. The read ends with ctx.
func ReadMain(ctx context.Context, c Conversation) ([]Entry, error) {
	res, err := readConversation(ctx, c, nil)
	if err != nil || res == nil {
		return nil, err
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
