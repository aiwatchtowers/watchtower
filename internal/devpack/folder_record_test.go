package devpack

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The record goes only where nothing is, or over a record of ours: the
// owner's file under that name and a link stay as they are, and the caller
// hears why nothing was recorded.
func TestFolderRecord_WriteKeepsWhatIsNotARecord(t *testing.T) {
	const theirs = `{"created":["a"],"skills":["b"]}` + "\n"
	mine := FolderRecord{Created: []string{".agents/hooks.json"}}
	for name, content := range map[string]string{
		"another shape": `{"mine": true}`, "malformed": "{", "an empty file": "", "an empty object": "{}\n",
	} {
		t.Run(name, func(t *testing.T) {
			folder, record := t.TempDir(), ""
			record = folderRecordPath(folder)
			require.NoError(t, os.MkdirAll(filepath.Dir(record), 0o755))
			require.NoError(t, os.WriteFile(record, []byte(content), 0o600))
			err := mine.Write(folder)
			require.ErrorContains(t, err, FolderRecordRel)
			assert.NotContains(t, err.Error(), folder)
			raw, err := os.ReadFile(record)
			require.NoError(t, err)
			assert.Equal(t, content, string(raw))
		})
	}
	for name, there := range map[string]bool{"a link to a record": true, "a link to nothing": false} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			record, target := folderRecordPath(folder), filepath.Join(folder, "target.json")
			require.NoError(t, os.MkdirAll(filepath.Dir(record), 0o755))
			if there {
				require.NoError(t, os.WriteFile(target, []byte(theirs), 0o600))
			}
			require.NoError(t, os.Symlink(target, record))
			require.ErrorContains(t, mine.Write(folder), FolderRecordRel)
			info, err := os.Lstat(record)
			require.NoError(t, err)
			assert.NotZero(t, info.Mode()&os.ModeSymlink)
			if !there {
				assert.NoFileExists(t, target)
				return
			}
			raw, err := os.ReadFile(target)
			require.NoError(t, err)
			assert.Equal(t, theirs, string(raw))
		})
	}
	folder := t.TempDir()
	require.NoError(t, mine.Write(folder))
	more := FolderRecord{Created: []string{".agents/hooks.json"}, Skills: []string{"s"}}
	require.NoError(t, more.Write(folder), "a record of ours")
	assert.Equal(t, more, ReadFolderRecord(folder))
}
