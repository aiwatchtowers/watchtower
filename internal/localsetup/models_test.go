package localsetup

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModels_ListIsValid(t *testing.T) {
	models := Models()
	require.NotEmpty(t, models)
	seen := map[string]bool{}
	for _, m := range models {
		assert.NotEmpty(t, m.Name)
		assert.NotEmpty(t, m.Line, m.Name)
		assert.Contains(t, m.Tag, ":", "Ollama lists a model with its tag")
		assert.Positive(t, m.DownloadGB, m.Name)
		assert.Positive(t, m.MinMemoryGB, m.Name)
		_, ok := parseVersion(m.MinOllama)
		assert.True(t, ok, "%s: %q", m.Name, m.MinOllama)
		for _, key := range []string{m.Name, m.Tag} {
			assert.False(t, seen[key], "%q is there twice", key)
			seen[key] = true
		}
	}
}

func TestModels_TheTestedOnes(t *testing.T) {
	assert.Equal(t, []Model{
		{Name: "Muse Glimmer 1.5", Tag: museTag, DownloadGB: 19, MinMemoryGB: 64, MinOllama: "0.40.25",
			Line: "The most accurate in our tests. Slower."},
		{Name: "Qwen 4 35B", Tag: qwenTag, DownloadGB: 36, MinMemoryGB: 64, MinOllama: "0.40.21",
			Line: "The fastest in our tests. Sometimes puts Chinese characters into answers."},
	}, Models())
}

func TestModels_ACallerCannotChangeTheList(t *testing.T) {
	Models()[0].Tag = "changed"
	assert.Equal(t, museTag, Models()[0].Tag)
}

func TestFind(t *testing.T) {
	for _, key := range []string{"Muse Glimmer 1.5", museTag, "muse glimmer 1.5", "Muse-Glimmer-1.5:30B"} {
		m, ok := Find(key)
		assert.True(t, ok, key)
		assert.Equal(t, museTag, m.Tag)
	}
	for _, key := range []string{"", "acme", "muse-glimmer-1.5"} {
		_, ok := Find(key)
		assert.False(t, ok, key)
	}
}

func TestWholeGiB(t *testing.T) {
	assert.Equal(t, 48, wholeGiB(48<<30))
	assert.Equal(t, 47, wholeGiB(48<<30-1))
}

func TestReadMachine(t *testing.T) {
	m, err := ReadMachine(t.TempDir())
	require.NoError(t, err)
	assert.Positive(t, m.MemoryGB)
	assert.Positive(t, m.FreeBytes)

	_, err = ReadMachine(filepath.Join(t.TempDir(), "absent"))
	require.Error(t, err)
}
