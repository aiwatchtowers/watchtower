package orchestrator

import (
	"encoding/json"
	"flag"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

var updateSettingLabels = flag.Bool("update-setting-labels", false, "rewrite testdata/setting_labels.json")

// settingLabelsGolden is the iPhone's copy of the setting titles, labels and
// defaults (WatchmanSettingChange): the phone's tests read this file, so a
// relabel here fails there until the phone follows.
type settingLabelsGolden struct {
	Titles   map[string]string            `json:"titles"`
	Defaults map[string]string            `json:"defaults"`
	Labels   map[string]map[string]string `json:"labels"`
}

// TestSettingLabelsGolden: testdata/setting_labels.json is what
// settingTitles, settingLabel and the defaults say today (-update-setting-labels
// rewrites it).
func TestSettingLabelsGolden(t *testing.T) {
	got := settingLabelsGolden{Titles: settingTitles, Defaults: map[string]string{}, Labels: map[string]map[string]string{}}
	for key, values := range db.WatchmanProjectSettingKeys {
		got.Defaults[key] = settingDefault(key)
		got.Labels[key] = map[string]string{}
		for _, v := range values {
			got.Labels[key][v] = settingLabel(key, v)
		}
	}
	const golden = "testdata/setting_labels.json"
	if *updateSettingLabels {
		b, err := json.MarshalIndent(got, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(golden, append(b, '\n'), 0o600))
	}
	b, err := os.ReadFile(golden)
	require.NoError(t, err)
	var want settingLabelsGolden
	require.NoError(t, json.Unmarshal(b, &want))
	assert.Equal(t, want, got, "run with -update-setting-labels and follow on the phone")
}
