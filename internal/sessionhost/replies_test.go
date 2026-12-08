package sessionhost

import (
	"fmt"
	"strings"
	"testing"
)

func TestQueueReplies_AFullQueueDropsAndLogs(t *testing.T) {
	var logged []string
	s := &session{key: sessionKey{row: 7}, logf: func(format string, args ...any) {
		logged = append(logged, fmt.Sprintf(format, args...))
	}}
	replies := make(chan []byte, 1)

	if !s.queueReplies(replies, []byte("\x1b[?0u")) {
		t.Fatal("a reply to an empty queue was not queued")
	}
	if len(logged) != 0 {
		t.Fatalf("logged %q for a queued reply", logged)
	}
	if s.queueReplies(replies, []byte(primaryDAReply)) {
		t.Fatal("a reply to a full queue was queued")
	}
	if want := fmt.Sprintf("session 7: dropped %d bytes", len(primaryDAReply)); len(logged) != 1 || !strings.Contains(logged[0], want) {
		t.Fatalf("logged = %q, want one drop line naming the session and the bytes", logged)
	}
	if got := string(<-replies); got != "\x1b[?0u" {
		t.Fatalf("queued = %q, want the first reply only", got)
	}
}
