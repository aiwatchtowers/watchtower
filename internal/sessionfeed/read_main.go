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

// ErrPartial comes with the entries of ReadMain and ReadMainFrom when the
// harness could not read a part of the conversation: they are what it could
// read, maybe none.
var ErrPartial = errors.New("a part of the conversation could not be read")

// ErrShort is ReadMainFrom's answer when the transcript is not the one the
// cursor was made in: it ends before the offset, or has no line end there. The
// conversation is to be read from its start.
var ErrShort = errors.New("the transcript is not the one that was read before")

// ReadMain is what the records of one conversation say, from its start, with
// no reader of its sub-agents: a task notification has no result, and a marker
// no status. It opens only c's own transcript. A conversation with no file yet
// has no entries; the errors are ReadMainFrom's.
func ReadMain(ctx context.Context, c Conversation) ([]Entry, error) {
	res, err := readMainFrom(ctx, c, nil)
	if res == nil {
		return nil, err
	}
	return res.Entries, err
}

// ReadMainFrom is ReadMain of what came after the cursor (nil = from the
// start); a Cursor of its Offset and Mark goes on from there. nil with no error
// is a conversation with no transcript there; a PulledFeed's may also be an
// empty Result or ErrPartial. A compressed rollout that cannot be read (corrupt,
// or too large) is an error here, where a feed only counts it; ErrPartial comes
// with the entries that were read, and ErrShort with none. The read ends with
// ctx.
//
// Unlike ReadMain it passes no record over in silence that may be the owner's:
// one over MaxLineBytes, broken, or in an unknown form is an owner entry with
// what can be read of it (passedEntries). So is a line typed in a turn that
// the agent has not taken yet (readQueue).
func ReadMainFrom(ctx context.Context, c Conversation, after *Cursor) (*Result, error) {
	res, err := readMainFrom(ctx, c, after)
	if res == nil {
		return nil, err
	}
	passed, perr := passedEntries(ctx, c, res.Passed)
	if perr != nil {
		return nil, perr
	}
	res.readQueue()
	res.Entries = append(res.Entries, passed...)
	if res.PartialPassed {
		return res, nil
	}
	return res, err
}

func readMainFrom(ctx context.Context, c Conversation, after *Cursor) (*Result, error) {
	c.MainOnly = true
	res, err := readConversation(ctx, c, after)
	if err != nil || res == nil {
		return nil, err
	}
	switch {
	case res.pastEnd:
		return nil, ErrShort
	case res.Unknown[unreadZstd] > 0:
		return nil, errCompressed
	case res.Unknown[tooLargeZstd] > 0:
		return nil, fmt.Errorf("reading the main thread: %w", rollout.ErrTooLarge)
	}
	if res.Partial {
		return res, ErrPartial
	}
	return res, nil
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
