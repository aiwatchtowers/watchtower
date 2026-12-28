package cmd

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/db"
)

// Start Watching puts the instruction that such a track kept into a new recipe,
// which reads nothing itself. A model still does not get it.
func TestLocalOnlyProof_WatchStartedAgainWithoutItsRecipe(t *testing.T) {
	for name, remove := range map[string]func(t *testing.T, e *proofEnv, a *db.Automation){
		"file removed": func(t *testing.T, e *proofEnv, a *db.Automation) {
			require.NoError(t, os.Remove(a.Path))
			_, err := automations.NewIndexer(e.d, e.ws, automations.RealClock{}).RescanPersonal(t.Context())
			require.NoError(t, err)
			_, err = e.d.UnbindRemovedWatchTracks()
			require.NoError(t, err)
		},
		"deleted": func(t *testing.T, e *proofEnv, a *db.Automation) {
			require.NoError(t, e.d.DeleteIdleAutomation(a.ID, db.NoPushBase, time.Now()))
		},
	} {
		for _, ticked := range [][]string{proofSources, {"meetings"}} {
			t.Run(name+", ticked "+strings.Join(ticked, "+"), func(t *testing.T) {
				e := newProofEnv(t, proofRun{provider: "claude", ticked: ticked}, []answer{
					{has: "ACTIVITY TITLES", text: `{"refs":[{"kind":"inbox","id":1}]}`}, {text: `{"events":[]}`}})
				id := scanMine(t, e, scansWhatItRead(e))
				track := func() *db.Track {
					tr, err := e.d.GetTrackByID(id)
					require.NoError(t, err)
					return tr
				}
				a, err := e.d.GetAutomation(track().AutomationID)
				require.NoError(t, err)
				remove(t, e, a)
				require.Zero(t, track().AutomationID)
				code, out := e.cli(t, "tracks", "start", fmt.Sprint(id))
				require.Zero(t, code, out)
				watchID := fmt.Sprint(track().AutomationID)

				show := func() string {
					_, shown := e.cli(t, "automations", "show", watchID, "--json")
					return shown
				}
				read := func() []string {
					return mcpResults(t, []toolUse{{"get_track", fmt.Sprintf(`{"id":%d}`, id)}, {"list_tracks", `{}`},
						{"get_automation", fmt.Sprintf(`{"automation":%q}`, watchID)}}, "--config", flagConfig, "--chat", "--surface", "main")
				}
				hidden := func(t *testing.T) {
					texts := read()
					t.Setenv(agentEnvMarkers[0], "1")
					for _, text := range append(texts, show()) {
						assert.Contains(t, text, "Refund decision")
						for _, m := range readBy {
							assert.NotContains(t, marksIn(text), m)
						}
						assert.Contains(t, text, "kept on this Mac")
					}
				}
				t.Run("before a scan", hidden)

				code, out = e.cli(t, "tracks", "enable", fmt.Sprint(id))
				require.Zero(t, code, out)
				before := len(e.cloud.starts(t))
				had := len(e.local.payload())
				for _, args := range [][]string{nil, {"--since", utc(time.Now().AddDate(0, 0, -20))}} {
					e.exec(t, `UPDATE tracks SET last_run_at = ? WHERE id = ?`, utc(time.Now().Add(-time.Hour)), id)
					code, out := e.cli(t, append([]string{"tracks", "scan", fmt.Sprint(id)}, args...)...)
					require.Zero(t, code, out)
				}
				assert.Empty(t, marksOf(marksIn(joinStarts(e.cloud.starts(t)[before:])), ticked...))
				scans := e.local.payload()[had:]
				assert.Contains(t, scans, "ACTIVITY TITLES", "Scan from asks on this Mac which titles matter")
				assert.Contains(t, marksIn(scans), "meetings/transcript", "the scan has the instruction")
				t.Run("after a scan", hidden)

				assert.Contains(t, marksIn(show()), "meetings/transcript", "the owner's own command")
				assert.Contains(t, marksIn(track().Instruction), "meetings/transcript", "the owner's screen")
				e.tick(t, proofRun{provider: "claude"})
				for _, text := range read() {
					assert.Contains(t, marksIn(text), "meetings/transcript", "nothing is ticked")
				}
			})
		}
	}
}
