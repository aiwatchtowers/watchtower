package localsetup

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	museTag = "muse-glimmer-1.5:30b"
	qwenTag = "qwen4:35b-a3b-nvfp4"
	gb      = 1_000_000_000
	plenty  = 500 * gb
)

func judge(t *testing.T, m Machine, installed []string, version string) (muse, qwen Judged) {
	t.Helper()
	got := Judge(Models(), m, installed, version)
	require.Len(t, got, 2)
	require.Equal(t, museTag, got[0].Tag)
	require.Equal(t, qwenTag, got[1].Tag)
	return got[0], got[1]
}

func TestJudge_Memory(t *testing.T) {
	for memory, fits := range map[int]bool{63: false, 64: true} {
		muse, qwen := judge(t, Machine{MemoryGB: memory, FreeBytes: plenty}, nil, "")
		assert.Equal(t, fits, muse.FitsMemory, "%d GB", memory)
		assert.Equal(t, fits, qwen.FitsMemory, "%d GB", memory)
		assert.Equal(t, fits, muse.Recommended, "%d GB", memory)
		assert.False(t, qwen.Recommended, "%d GB: only the first that fits", memory)
	}
}

// Both models of today's list need the same memory; others may not.
func TestJudge_MemoryWithDifferentLimits(t *testing.T) {
	small, big := Model{Tag: "acme:1b", MinMemoryGB: 64}, Model{Tag: "acme:2b", MinMemoryGB: 128}
	type flags struct{ fits, recommended bool }
	for name, tc := range map[string]struct {
		list   []Model
		memory int
		want   [2]flags
	}{
		"none":                     {[]Model{small, big}, 63, [2]flags{}},
		"the first, at its limit":  {[]Model{small, big}, 64, [2]flags{{true, true}, {}}},
		"the first, under the big": {[]Model{small, big}, 127, [2]flags{{true, true}, {}}},
		"both":                     {[]Model{small, big}, 128, [2]flags{{true, true}, {true, false}}},
		"only the second":          {[]Model{big, small}, 64, [2]flags{{}, {true, true}}},
	} {
		got := Judge(tc.list, Machine{MemoryGB: tc.memory, FreeBytes: plenty}, nil, "")
		for i, want := range tc.want {
			assert.Equal(t, want, flags{got[i].FitsMemory, got[i].Recommended}, "%s: %s", name, got[i].Tag)
		}
	}
}

func TestJudge_Disk(t *testing.T) {
	for name, tc := range map[string]struct {
		free      int64
		installed []string
		fits      bool
	}{
		"28 GB":                       {28 * gb, nil, false},
		"one byte short":              {29*gb - 1, nil, false},
		"29 GB":                       {29 * gb, nil, true},
		"installed, 1 GB":             {gb, []string{"acme:latest", museTag}, true},
		"installed in another case":   {gb, []string{"Muse-Glimmer-1.5:30B"}, true},
		"another tag installed, 1 GB": {gb, []string{"muse-glimmer-1.5:latest"}, false},
	} {
		muse, _ := judge(t, Machine{MemoryGB: 64, FreeBytes: tc.free}, tc.installed, "")
		assert.Equal(t, tc.fits, muse.FitsDisk, name)
		assert.True(t, muse.Recommended, "%s: the disk does not change what is recommended", name)
	}
}

func TestJudge_Version(t *testing.T) {
	for version, needsNewer := range map[string]struct{ muse, qwen bool }{
		"0.40.10":     {true, true},
		"0.40.9":      {true, true},
		"0.40.21":     {true, false},
		"0.40.25":     {false, false},
		"0.40.25-rc1": {false, false},
		"0.41.0":      {false, false},
		"1.0.0":       {false, false},
		"0.0.0":       {false, false}, // Ollama built from source
		"":            {false, false},
		"dev-build":   {false, false},
		"0.40":        {false, false},
		"0.-1.0":      {false, false},
	} {
		muse, qwen := judge(t, Machine{MemoryGB: 64, FreeBytes: plenty}, nil, version)
		assert.Equal(t, needsNewer.muse, muse.NeedsNewerOllama, "%q", version)
		assert.Equal(t, needsNewer.qwen, qwen.NeedsNewerOllama, "%q", version)
	}
}

func TestJudge_NoModelsIsAnEmptyList(t *testing.T) {
	assert.NotNil(t, Judge(nil, Machine{}, nil, ""))
}
