package peerorigin

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUnwrap(t *testing.T) {
	cases := []struct {
		name   string
		origin string
		text   string
		line   string
		ok     bool
	}{
		{"peer", `{"kind":"peer"}`, "  Agent message from session 7: hi\n", "Agent message from session 7: hi", true},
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
