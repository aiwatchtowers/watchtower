package dbshell

import (
	"bytes"
	"flag"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func sampleResult() Result {
	return Result{
		Columns: []string{"id", "name", "note", "score"},
		Rows: [][]any{
			{int64(1), "alpha", nil, 1.5},
			{int64(22), "béta", "tab\there\nnew line", int64(-3)},
			{int64(333), `back\slash "q" <tag>`, "", 0.25},
		},
	}
}

func TestFormat_TableTSVJSON(t *testing.T) {
	for _, m := range []Mode{ModeTable, ModeTSV, ModeJSON} {
		t.Run(m.String(), func(t *testing.T) {
			var buf bytes.Buffer
			require.NoError(t, Write(&buf, m, sampleResult()))
			golden := filepath.Join("testdata", "format_"+m.String()+".golden")
			if *update {
				require.NoError(t, os.WriteFile(golden, buf.Bytes(), 0o600))
			}
			want, err := os.ReadFile(golden)
			require.NoError(t, err)
			assert.Equal(t, string(want), buf.String())
		})
	}
}

func TestFormat_NoRowsAndNoColumns(t *testing.T) {
	empty := Result{Columns: []string{"a", "b"}}
	none := Result{}
	cases := []struct {
		m           Mode
		empty, none string
	}{
		{ModeTable, "a  b\n-  -\n", ""},
		{ModeTSV, "a\tb\n", ""},
		{ModeJSON, "[]\n", "[]\n"},
	}
	for _, c := range cases {
		var buf bytes.Buffer
		require.NoError(t, Write(&buf, c.m, empty))
		assert.Equal(t, c.empty, buf.String(), c.m.String())
		buf.Reset()
		require.NoError(t, Write(&buf, c.m, none))
		assert.Equal(t, c.none, buf.String(), c.m.String())
	}
}

func TestFormat_BlobAndNull(t *testing.T) {
	long := bytes.Repeat([]byte{0xab}, 40)
	assert.Equal(t, "x'00ff10' (3 bytes)", Cell([]byte{0x00, 0xff, 0x10}))
	assert.Equal(t, "x'' (0 bytes)", Cell([]byte(nil)), "an empty BLOB reads as a nil slice")
	assert.Equal(t, "x'"+strings.Repeat("ab", 32)+"…' (40 bytes)", Cell(long))
	assert.Equal(t, "NULL", Cell(nil))

	res := Result{Columns: []string{"b", "n"}, Rows: [][]any{{[]byte{1, 2}, nil}}}
	var buf bytes.Buffer
	require.NoError(t, Write(&buf, ModeTable, res))
	assert.Equal(t, tableOf([]string{"b", "n"}, []string{"x'0102' (2 bytes)", "NULL"}), buf.String())

	buf.Reset()
	require.NoError(t, Write(&buf, ModeTSV, res))
	assert.Equal(t, "b\tn\nx'0102' (2 bytes)\t\\N\n", buf.String())

	buf.Reset()
	require.NoError(t, Write(&buf, ModeJSON, res))
	assert.Equal(t, `[{"b":"x'0102' (2 bytes)","n":null}]`+"\n", buf.String())
}

// tableOf is the expected table of one row, built by hand.
func tableOf(cols, row []string) string {
	pad := func(s string, w int) string { return s + strings.Repeat(" ", w-len([]rune(s))) }
	var b strings.Builder
	widths := make([]int, len(cols))
	for i := range cols {
		widths[i] = max(len([]rune(cols[i])), len([]rune(row[i])))
	}
	line := func(cells []string) {
		for i, c := range cells {
			if i == len(cells)-1 {
				b.WriteString(c + "\n")
			} else {
				b.WriteString(pad(c, widths[i]) + "  ")
			}
		}
	}
	line(cols)
	dashes := make([]string, len(cols))
	for i := range cols {
		dashes[i] = strings.Repeat("-", widths[i])
	}
	line(dashes)
	line(row)
	return b.String()
}

func TestFormat_OtherValues(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	assert.Equal(t, "2026-01-02T03:04:05Z", Cell(ts))
	assert.Equal(t, "1", Cell(true))
	assert.Equal(t, "2.5", Cell(2.5))

	var buf bytes.Buffer
	res := Result{Columns: []string{"inf", "t"}, Rows: [][]any{{math.Inf(1), ts}}}
	require.NoError(t, Write(&buf, ModeJSON, res))
	assert.Equal(t, `[{"inf":"+Inf","t":"2026-01-02T03:04:05Z"}]`+"\n", buf.String())
}
