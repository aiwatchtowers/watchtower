package watchman

import (
	"bytes"
	"encoding/json"
	"regexp"
)

// jsonString is a string of a valid JSON text, quotes included.
var jsonString = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// secretKey is a JSON key whose value is a secret whatever it looks like: one
// of the names, alone or as the last part of a longer one (db_password,
// X-Api-Key, accessToken).
var secretKey = regexp.MustCompile(`(?i)(?:password|passwd|secret|token|api[_-]?key|authorization)$`)

// RedactInput is a tool call's input with every secret in its strings
// replaced, keys and nested values too, and the whole value of a key named
// like a secret (secretKey), unless it is empty or null. Each string is
// decoded first: in the JSON text an escape such as \n stands right before the
// secret and hides where it starts. The rest of the text stays byte for byte.
// An input that is not JSON (a shell command) is redacted as plain text.
// changed says whether anything was cut.
func RedactInput(input json.RawMessage) (redacted json.RawMessage, changed bool) {
	if !json.Valid(input) {
		s := Redact(string(input))
		return json.RawMessage(s), s != string(input)
	}
	var out bytes.Buffer
	rest := []byte(input)
	for {
		at := jsonString.FindIndex(rest)
		if at == nil {
			out.Write(rest)
			return out.Bytes(), changed
		}
		out.Write(rest[:at[0]])
		clean, name, cut := redactJSONString(rest[at[0]:at[1]])
		out.Write(clean)
		changed = changed || cut
		rest = rest[at[1]:]
		// In valid JSON only a key has a colon after it.
		value := bytes.TrimLeft(rest, " \t\r\n")
		if len(value) == 0 || value[0] != ':' || !secretKey.MatchString(name) {
			continue
		}
		value = bytes.TrimLeft(value[1:], " \t\r\n")
		var raw json.RawMessage
		if json.NewDecoder(bytes.NewReader(value)).Decode(&raw) != nil {
			continue // not reached: the input is valid
		}
		switch string(raw) {
		case `""`, `null`, `"` + secretMark + `"`:
			continue
		}
		out.Write(rest[:len(rest)-len(value)])
		out.WriteString(`"` + secretMark + `"`)
		changed = true
		rest = value[len(raw):]
	}
}

// redactJSONString is a quoted JSON string without its secrets, byte for byte
// the same when it has none, and what it stood for before.
func redactJSONString(quoted []byte) (clean []byte, text string, changed bool) {
	if json.Unmarshal(quoted, &text) != nil { // not a string after all: nothing of it is kept
		return []byte(`"` + secretMark + `"`), "", true
	}
	redacted := Redact(text)
	if redacted == text {
		return quoted, text, false
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(redacted) // a string always encodes
	return bytes.TrimSpace(out.Bytes()), text, true
}
