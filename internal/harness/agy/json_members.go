package agy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

// The owner's files are edited member by member, so every byte of a member
// that is not ours stays as it is.

// member is one key of a JSON object: raw[start:end] is `"key": value`,
// raw[value:end] the value.
type member struct {
	key               string
	start, value, end int
}

var errNoObject = errors.New("not a JSON object")

// objectMembers reads raw, which must be one JSON object with no key twice.
func objectMembers(raw []byte) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil {
		return nil, err //nolint:wrapcheck // the caller names the file
	} else if tok != json.Delim('{') {
		return nil, errNoObject
	}
	var out []member
	for dec.More() {
		at := int(dec.InputOffset())
		tok, err := dec.Token()
		if err != nil {
			return nil, err //nolint:wrapcheck // as above
		}
		m := member{key: tok.(string)} // the decoder takes no other key
		m.start = at + bytes.IndexByte(raw[at:], '"')
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err //nolint:wrapcheck // as above
		}
		m.end = int(dec.InputOffset())
		m.value = m.end - len(v)
		if indexOf(out, m.key) >= 0 {
			return nil, fmt.Errorf("the key %q is there twice", m.key)
		}
		out = append(out, m)
	}
	if _, err := dec.Token(); err != nil { // the closing brace
		return nil, err //nolint:wrapcheck // as above
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("text after the JSON object")
	}
	return out, nil
}

func indexOf(ms []member, key string) int {
	return slices.IndexFunc(ms, func(m member) bool { return m.key == key })
}

// setMember is the object raw with key set to v, at depth levels below the
// file's top. A new key goes last.
func setMember(raw []byte, key string, v any, depth int) ([]byte, error) {
	ms, err := objectMembers(raw)
	if err != nil {
		return nil, err
	}
	indent := bytes.Repeat([]byte("  "), depth+1)
	val, err := encodeJSON(v, string(indent))
	if err != nil {
		return nil, err
	}
	if i := indexOf(ms, key); i >= 0 {
		return slices.Concat(raw[:ms[i].value], val, raw[ms[i].end:]), nil
	}
	name, err := encodeJSON(key, "")
	if err != nil {
		return nil, err
	}
	entry := slices.Concat([]byte("\n"), indent, name, []byte(": "), val)
	if n := len(ms); n > 0 {
		return slices.Concat(raw[:ms[n-1].end], []byte(","), entry, raw[ms[n-1].end:]), nil
	}
	open, end := bytes.IndexByte(raw, '{')+1, bytes.LastIndexByte(raw, '}')
	return slices.Concat(raw[:open], entry, []byte("\n"), indent[2:], raw[end:]), nil
}

// dropMember is the object raw without key.
func dropMember(raw []byte, key string) ([]byte, error) {
	ms, err := objectMembers(raw)
	if err != nil {
		return nil, err
	}
	i := indexOf(ms, key)
	switch {
	case i < 0:
		return raw, nil
	case i > 0:
		return slices.Concat(raw[:ms[i-1].end], raw[ms[i].end:]), nil
	case len(ms) > 1:
		return slices.Concat(raw[:ms[0].start], raw[ms[1].start:]), nil
	}
	return slices.Concat(raw[:bytes.IndexByte(raw, '{')+1], raw[bytes.LastIndexByte(raw, '}'):]), nil
}

// encodeJSON is v indented under prefix, shell operators unescaped.
func encodeJSON(v any, prefix string) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent(prefix, "  ")
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("agy: encoding an entry: %w", err)
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// decodeJSON is raw's value with its numbers as written.
func decodeJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	err := dec.Decode(&v)
	return v, err //nolint:wrapcheck // the caller names the file
}
