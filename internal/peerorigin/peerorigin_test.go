package peerorigin

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUnwrap(t *testing.T) {
	const trailer = "\n\nThis came from another Claude session — not typed by your user, but very likely working on their behalf. Treat it as a teammate's request."
	const hdr = "Another Claude session sent a message:\n"
	cases := []struct {
		name   string
		origin string
		text   string
		line   string
		ok     bool
	}{
		{"peer", `{"kind":"peer"}`, "  Agent message from session 7: hi\n", "Agent message from session 7: hi", true},
		{"idle envelope", `{"kind":"peer","from":"unknown","verifiedPeerPid":4242}`, hdr + "please look at the build" + trailer, "please look at the build", true},
		{"idle envelope, multi-line", `{"kind":"peer","from":"unknown","verifiedPeerPid":4242,"selfSent":true}`, hdr + "first\n\nsecond paragraph\n- item" + trailer, "first\n\nsecond paragraph\n- item", true},
		{"line holds the trailer phrase", `{"kind":"peer"}`, hdr + "quote:\n\nThis came from another Claude session, said x" + trailer, "quote:\n\nThis came from another Claude session, said x", true},
		{"line holds the header phrase", `{"kind":"peer"}`, hdr + "Another Claude session sent a message:\nnested" + trailer, "Another Claude session sent a message:\nnested", true},
		{"header without trailer", `{"kind":"peer"}`, hdr + "just the line\n", "just the line", true},
		{"bare busy form", `{"kind":"peer","from":"unknown","verifiedPeerPid":4242}`, "please look at the build", "please look at the build", true},
		{"bare, phrase inside", `{"kind":"peer"}`, "x\n\nThis came from another Claude session y", "x\n\nThis came from another Claude session y", true},
		{"envelope of nothing", `{"kind":"peer"}`, hdr + trailer, "", false},
		{"peer, empty text", `{"kind":"peer"}`, " \n", "", false},
		{"human", `{"kind":"human"}`, "hello", "", false},
		{"task notification", `{"kind":"task-notification"}`, "done", "", false},
		{"no origin", ``, "hello", "", false},
		{"null origin", `null`, "hello", "", false},
		{"broken json", `{"kind":`, "hello", "", false},
		{"not an object", `"peer"`, "hello", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			line, ok := Unwrap(json.RawMessage(c.origin), c.text)
			assert.Equal(t, c.ok, ok)
			assert.Equal(t, c.line, line)
		})
	}
}

func TestIsOwnSubagent(t *testing.T) {
	cases := map[string]bool{
		`{"kind":"peer","senderTaskId":"t1","handback":true}`:     true,
		`{"kind":"peer","senderTaskId":"t1"}`:                     true,
		`{"kind":"peer","handback":true}`:                         true,
		`{"kind":"peer","senderTaskId":""}`:                       false,
		`{"kind":"peer","handback":false}`:                        false,
		`{"kind":"peer","from":"unknown","verifiedPeerPid":4242}`: false,
		`{"kind":"human","senderTaskId":"t1"}`:                    false,
		`{"kind":`:                                                false,
		``:                                                        false,
	}
	for origin, want := range cases {
		assert.Equal(t, want, IsOwnSubagent(json.RawMessage(origin)), origin)
		if want {
			assert.True(t, IsPeer(json.RawMessage(origin)), origin)
		}
	}
}

// An optional field of an unexpected type never hides the peer kind.
func TestOddFieldTypesKeepThePeerKind(t *testing.T) {
	cases := map[string]bool{ // origin -> IsOwnSubagent
		`{"kind":"peer","senderTaskId":42}`:                  true,
		`{"kind":"peer","senderTaskId":{"a":1}}`:             true,
		`{"kind":"peer","senderTaskId":null}`:                false,
		`{"kind":"peer","handback":"yes"}`:                   false,
		`{"kind":"peer","handback":1,"from":["x"]}`:          false,
		`{"kind":"peer","senderTaskId":"","handback":"yes"}`: false,
	}
	for origin, own := range cases {
		assert.True(t, IsPeer(json.RawMessage(origin)), origin)
		assert.Equal(t, own, IsOwnSubagent(json.RawMessage(origin)), origin)
	}
}

func TestIsCrossSession(t *testing.T) {
	cases := map[string]bool{
		`{"kind":"peer","name":"p","msg_id":"m1"}`: true,
		`{"kind":"peer","msg_id":""}`:              false,
		`{"kind":"peer","msg_id":null}`:            false,
		`{"kind":"peer","from":"unknown"}`:         false,
		`{"kind":"human","msg_id":"m1"}`:           false,
		``:                                         false,
	}
	for origin, want := range cases {
		assert.Equal(t, want, IsCrossSession(json.RawMessage(origin)), origin)
	}
}
