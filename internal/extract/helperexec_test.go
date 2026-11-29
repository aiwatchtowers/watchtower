package extract

import (
	"context"
	"io/fs"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// selfNiceScript sets p to the shell's own nice value, read at once: the
// helper runs niced from its first instruction, with no window to wait out.
const selfNiceScript = `p=$(ps -o nice= -p $$ | tr -d ' ')`

func requirePS(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("ps not available")
	}
}

// The OCR helper runs at the helpers' nice value.
func TestHelperOCRRunsNiced(t *testing.T) {
	requirePS(t)
	helper, _ := fakeHelper(t, selfNiceScript+`; echo "{\"pages\":[{\"index\":0,\"text\":\"$p\"}]}"`)
	got, err := NewHelperOCR(helper, 30*time.Second).Recognize(context.Background(), "/tmp/x.png", nil)
	require.NoError(t, err)
	assert.Equal(t, strconv.Itoa(helperNice), got[0])
}

// The PDF helper runs at the helpers' nice value.
func TestPDFHelperRunsNiced(t *testing.T) {
	requirePS(t)
	x := &Extractor{PDFHelper: []string{"/bin/sh", "-c", selfNiceScript + `; echo "{\"ok\":true,\"pages\":[{\"index\":0,\"text\":\"$p\"}]}"`, "sh"}}
	pages, ok, err := x.parsePDF(context.Background(), "/tmp/x.pdf")
	require.NoError(t, err)
	require.True(t, ok)
	require.Len(t, pages, 1)
	assert.Equal(t, strconv.Itoa(helperNice), strings.TrimSpace(pages[0].Text))
}

// A process below the helpers' nice value wraps the helper in nice with
// the difference; one at or past it runs the helper as is.
func TestNiceArgv(t *testing.T) {
	args := []string{"helper-argv0", "a", "b"}
	path, argv, wrap := niceArgv(0, "/opt/helper", args)
	assert.True(t, wrap)
	assert.Equal(t, nicePath, path)
	assert.Equal(t, []string{nicePath, "-n", "10", "--", "/opt/helper", "a", "b"}, argv)

	_, argv, wrap = niceArgv(4, "/opt/helper", []string{"/opt/helper"})
	assert.True(t, wrap)
	assert.Equal(t, []string{nicePath, "-n", "6", "--", "/opt/helper"}, argv)

	for _, own := range []int{10, 15} {
		path, argv, wrap := niceArgv(own, "/opt/helper", args)
		assert.False(t, wrap, "own nice %d", own)
		assert.Equal(t, "/opt/helper", path)
		assert.Equal(t, args, argv)
	}
}

// A missing helper fails with cmd.Start's own error, not as nice's
// non-zero exit.
func TestRunHelperMissingBinaryFailsAtStart(t *testing.T) {
	cmd := exec.Command("/nonexistent/watchtower-helper")
	err := RunHelper(cmd, func(string, ...any) {})
	require.ErrorIs(t, err, fs.ErrNotExist)
	var exitErr *exec.ExitError
	assert.NotErrorAs(t, err, &exitErr)
}
