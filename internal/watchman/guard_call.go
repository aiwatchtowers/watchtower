package watchman

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// GuardCheckedCall is a stopped call as Watchman's check reads it. The guard
// hook stores it as the guard_text of an open check, since the item has no
// other place for the folder and the word that stopped the call, and of an
// owner's stop of any tool but a shell command, which is stored as it is.
type GuardCheckedCall struct {
	Tool string `json:"tool"`
	Cwd  string `json:"cwd"`
	Word string `json:"word"` // the word or path that stopped the call; "" when none is known
	// Call is the whole call: a shell command, or another tool's input.
	Call string `json:"call"`
	// Description is what the agent wrote about a shell command. It is not
	// run and proves nothing.
	Description string `json:"description,omitempty"`
}

// StoredText is the call as guard_text holds it, every secret redacted.
func (c GuardCheckedCall) StoredText() (string, error) {
	for _, s := range []*string{&c.Tool, &c.Cwd, &c.Word, &c.Description} {
		*s = Redact(*s)
	}
	call, _ := RedactInput(json.RawMessage(c.Call))
	c.Call = string(call)
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false) // a command keeps its < > &
	if err := enc.Encode(c); err != nil {
		return "", fmt.Errorf("storing a stopped call: %w", err)
	}
	return string(bytes.TrimSpace(out.Bytes())), nil
}

// ReadGuardCheckedCall reads StoredText back.
func ReadGuardCheckedCall(text string) (GuardCheckedCall, error) {
	var c GuardCheckedCall
	if err := json.Unmarshal([]byte(text), &c); err != nil {
		return c, fmt.Errorf("reading a stopped call: %w", err)
	}
	return c, nil
}
