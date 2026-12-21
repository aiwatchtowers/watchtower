package chatstore

import (
	"bytes"
	"encoding/json"

	"watchtower/internal/chat"
)

// compactJSON marshals v without HTML escaping and without the encoder's
// trailing newline.
func compactJSON(v any) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return string(bytes.TrimRight(b.Bytes(), "\n")), nil
}

// stepArgsJSON is a tool call's arguments as a step keeps them: without the
// text of an artifact edit (chat.StepArgs).
func stepArgsJSON(name string, raw json.RawMessage) string {
	return argsJSON(chat.StepArgs(name, raw))
}

// argsJSON is a tool_start's args as the Swift decoder stores them: the
// object (or array) re-serialized with sorted keys, "{}" for anything else.
func argsJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "{}"
	}
	switch v.(type) {
	case map[string]any, []any:
	default:
		return "{}"
	}
	s, err := compactJSON(v)
	if err != nil {
		return "{}"
	}
	return s
}

// sourcesJSON is ChatSource.encodeList: "[]" for none.
func sourcesJSON(sources []chat.Source) string {
	if len(sources) == 0 {
		return "[]"
	}
	s, err := compactJSON(sources)
	if err != nil {
		return "[]"
	}
	return s
}

// metaJSON is ChatArtifactQueries.encodeMeta: sorted keys, "{}" for none.
func metaJSON(meta map[string]string) (string, error) {
	if len(meta) == 0 {
		return "{}", nil
	}
	return compactJSON(meta)
}
