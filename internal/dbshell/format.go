package dbshell

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Mode is the shell's output mode.
type Mode int

const (
	// ModeTable prints an aligned table with a header, NULL as NULL.
	ModeTable Mode = iota
	// ModeTSV prints tab-separated lines with a header; a backslash, tab,
	// newline or carriage return in a value is escaped (\\, \t, \n, \r) and
	// NULL is \N.
	ModeTSV
	// ModeJSON prints one JSON array of row objects per statement.
	ModeJSON
)

// String is the mode's name, as .mode takes it.
func (m Mode) String() string {
	switch m {
	case ModeTable:
		return "table"
	case ModeTSV:
		return "tsv"
	case ModeJSON:
		return "json"
	}
	return fmt.Sprintf("Mode(%d)", int(m))
}

// ParseMode reads a mode name.
func ParseMode(s string) (Mode, error) {
	for _, m := range []Mode{ModeTable, ModeTSV, ModeJSON} {
		if s == m.String() {
			return m, nil
		}
	}
	return 0, fmt.Errorf("unknown mode %q", s)
}

// Result is one statement's columns and rows, each value as database/sql
// scanned it into an any.
type Result struct {
	Columns []string
	Rows    [][]any
}

// blobShown is how many leading bytes of a BLOB are shown.
const blobShown = 32

// Cell is v as text: NULL for nil, a BLOB as x'…' with at most its first 32
// bytes and its length, a time in RFC 3339.
func Cell(v any) string {
	switch v := v.(type) {
	case nil:
		return "NULL"
	case []byte:
		return blob(v)
	case string:
		return v
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	case bool:
		if v {
			return "1"
		}
		return "0"
	case time.Time:
		return v.Format(time.RFC3339Nano)
	}
	return fmt.Sprint(v)
}

func blob(b []byte) string {
	more := ""
	shown := b
	if len(b) > blobShown {
		shown, more = b[:blobShown], "…"
	}
	return fmt.Sprintf("x'%s%s' (%d bytes)", hex.EncodeToString(shown), more, len(b))
}

// Write prints r in mode m. A result with no columns (a statement that
// returns no rows) prints nothing, except in JSON mode, which prints [].
func Write(w io.Writer, m Mode, r Result) error {
	var b bytes.Buffer
	switch m {
	case ModeTable:
		writeTable(&b, r)
	case ModeTSV:
		writeTSV(&b, r)
	case ModeJSON:
		if err := writeJSON(&b, r); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown mode %v", m)
	}
	_, err := w.Write(b.Bytes())
	return err
}

// tableEscaper keeps a cell on one line, so the columns stay aligned.
var tableEscaper = strings.NewReplacer("\n", `\n`, "\r", `\r`, "\t", `\t`)

func writeTable(b *bytes.Buffer, r Result) {
	if len(r.Columns) == 0 {
		return
	}
	lines := make([][]string, 0, len(r.Rows)+2)
	lines = append(lines, escapeAll(tableEscaper, r.Columns))
	widths := make([]int, len(r.Columns))
	for i, c := range lines[0] {
		widths[i] = utf8.RuneCountInString(c)
	}
	for _, row := range r.Rows {
		cells := make([]string, len(r.Columns))
		for i := range cells {
			if i < len(row) {
				cells[i] = tableEscaper.Replace(Cell(row[i]))
			}
			widths[i] = max(widths[i], utf8.RuneCountInString(cells[i]))
		}
		lines = append(lines, cells)
	}
	dashes := make([]string, len(widths))
	for i, n := range widths {
		dashes[i] = strings.Repeat("-", n)
	}
	lines = append(lines[:1], append([][]string{dashes}, lines[1:]...)...)
	for _, cells := range lines {
		for i, c := range cells {
			b.WriteString(c)
			if i == len(cells)-1 {
				b.WriteByte('\n')
				continue
			}
			b.WriteString(strings.Repeat(" ", widths[i]-utf8.RuneCountInString(c)+2))
		}
	}
}

var tsvEscaper = strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`)

func writeTSV(b *bytes.Buffer, r Result) {
	if len(r.Columns) == 0 {
		return
	}
	b.WriteString(strings.Join(escapeAll(tsvEscaper, r.Columns), "\t") + "\n")
	for _, row := range r.Rows {
		cells := make([]string, len(r.Columns))
		for i := range cells {
			switch {
			case i >= len(row):
			case row[i] == nil:
				cells[i] = `\N`
			default:
				cells[i] = tsvEscaper.Replace(Cell(row[i]))
			}
		}
		b.WriteString(strings.Join(cells, "\t") + "\n")
	}
}

func escapeAll(r *strings.Replacer, ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = r.Replace(s)
	}
	return out
}

// writeJSON writes the rows as objects whose keys keep the columns' order.
func writeJSON(b *bytes.Buffer, r Result) error {
	b.WriteByte('[')
	for n, row := range r.Rows {
		if n > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('{')
		for i, col := range r.Columns {
			if i > 0 {
				b.WriteByte(',')
			}
			var v any
			if i < len(row) {
				v = row[i]
			}
			if err := jsonValue(b, col); err != nil {
				return err
			}
			b.WriteByte(':')
			if err := jsonValue(b, jsonCell(v)); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	}
	b.WriteString("]\n")
	return nil
}

// jsonCell is v as JSON gets it: numbers and null as they are, an infinity
// (JSON has none) and every other value as Cell's text.
func jsonCell(v any) any {
	switch v := v.(type) {
	case nil, int64, bool:
		return v
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return Cell(v)
		}
		return v
	}
	return Cell(v)
}

// jsonValue appends v's JSON without HTML escaping.
func jsonValue(b *bytes.Buffer, v any) error {
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encoding a JSON value: %w", err)
	}
	b.Write(bytes.TrimSuffix(tmp.Bytes(), []byte("\n")))
	return nil
}
