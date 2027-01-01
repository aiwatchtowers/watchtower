package watchman

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestIsLoosening_AllPairs: every from → to pair of auto_merge, the missing
// row ("" = all) and an unknown value included. An unknown to is loosening;
// an unknown from reads as off.
func TestIsLoosening_AllPairs(t *testing.T) {
	vals := []string{"off", "umbrella", "all", "", "bogus"}
	// rank as a from: "" = all, unknown = off.
	fromRank := map[string]int{"off": 0, "umbrella": 1, "all": 2, "": 2, "bogus": 0}
	toRank := map[string]int{"off": 0, "umbrella": 1, "all": 2, "": 2}
	for _, from := range vals {
		for _, to := range vals {
			r, known := toRank[to]
			want := !known || r > fromRank[from]
			assert.Equal(t, want, IsLoosening("auto_merge", from, to), "%q → %q", from, to)
		}
	}
	assert.True(t, IsLoosening("auto_merge", "off", "umbrella"))
	assert.False(t, IsLoosening("auto_merge", "all", "off"))
	assert.True(t, IsLoosening("auto_merge", "all", "bogus"))
	assert.True(t, IsLoosening("no_such_key", "off", "off"), "an unknown key is never taken as tightening")
}

func TestValidProjectSetting(t *testing.T) {
	assert.Equal(t, map[string][]string{"auto_merge": {"off", "umbrella", "all"}, "review_design": {"me", "watchman"},
		"review_spec": {"me", "watchman"}, "review_plan": {"me", "watchman"}, "checkin_every": {"off", "6h", "4h", "3h", "2h", "1h", "30m", "15m"},
		"parallel_sessions": {"1", "2", "3", "4", "5", "6"}}, ProjectSettingKeys)
	for _, v := range []string{"off", "umbrella", "all"} {
		assert.NoError(t, ValidProjectSetting("auto_merge", v))
	}
	for _, key := range []string{"review_design", "review_spec", "review_plan"} {
		assert.NoError(t, ValidProjectSetting(key, "me"))
		assert.NoError(t, ValidProjectSetting(key, "watchman"))
		assert.Error(t, ValidProjectSetting(key, "off"))
		assert.True(t, IsLoosening(key, "me", "watchman"))
		assert.False(t, IsLoosening(key, "watchman", "me"))
		assert.False(t, IsLoosening(key, "", "me"), "the missing row is Watchman's")
	}
	assert.True(t, IsLoosening("parallel_sessions", "", "4"), "the missing row is 3")
	assert.False(t, IsLoosening("parallel_sessions", "", "3"))
	assert.False(t, IsLoosening("parallel_sessions", "", "1"))
	assert.Error(t, ValidProjectSetting("auto_merge", "maybe"))
	assert.Error(t, ValidProjectSetting("auto_merge", ""))
	assert.Error(t, ValidProjectSetting("foo", "off"))
}
