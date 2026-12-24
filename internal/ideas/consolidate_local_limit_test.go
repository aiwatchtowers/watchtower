package ideas

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
)

type unitRig struct {
	t   *testing.T
	d   *db.DB
	gen *limitGen
	p   *Pipeline
	ids map[string]int64 // name → stream digest id
	log bytes.Buffer
}

// newUnitRig stores one stream digest with one idea per name.
func newUnitRig(t *testing.T, names ...string) *unitRig {
	t.Helper()
	r := &unitRig{t: t, d: newTestDB(t), gen: &limitGen{bad: map[string]error{}}, ids: map[string]int64{}}
	seedWorkspace(t, r.d)
	for _, name := range names {
		r.ids[name] = seedStreamDigestIdeas(t, r.d, "gmail", 1, []streamTopic{{Title: "topic", Summary: "s",
			Ideas: []streamCandidate{{Text: "text " + name, Author: "Ann", Ref: "gmail:1:thr-" + name}}}})
	}
	r.p = New(r.d, testCfg(), r.gen, log.New(&r.log, "", 0))
	return r
}

func (r *unitRig) run() (int, error) {
	proposed, _, err := r.p.runConsolidate(context.Background())
	return proposed, err
}

func (r *unitRig) floor() int64 {
	r.t.Helper()
	_, stream, _, err := r.d.GetIdeasFloors()
	require.NoError(r.t, err)
	return stream
}

func (r *unitRig) rows() []string { return localRows(r.t, r.d, "ideas.consolidate") }

func (r *unitRig) titles() []string {
	r.t.Helper()
	ideas, err := r.d.ListIdeas(db.IdeaFilter{})
	require.NoError(r.t, err)
	var out []string
	for _, idea := range ideas {
		out = append(out, idea.Title)
	}
	slices.Sort(out)
	return out
}

func TestIdeas01_LocalUnitSkippedAfterThree(t *testing.T) {
	r := newUnitRig(t, "a", "b", "poison", "d")
	r.gen.bad["poison"] = badReply()
	item := fmt.Sprintf("stream digest %d", r.ids["poison"])

	proposed, err := r.run()
	require.ErrorIs(t, err, digest.ErrLocalRetry)
	assert.Equal(t, 2, proposed, "the half that worked is reported")
	assert.Equal(t, []string{"a b poison d", "a b", "poison d", "poison"}, r.gen.took())
	assert.Equal(t, []string{"failing " + item + " 1"}, r.rows())
	assert.Equal(t, r.ids["b"], r.floor())

	_, err = r.run()
	require.Error(t, err)
	assert.Equal(t, []string{"poison"}, r.gen.took(), "a unit that failed goes alone")
	assert.Equal(t, r.ids["b"], r.floor())

	proposed, err = r.run()
	require.NoError(t, err)
	assert.Equal(t, 1, proposed)
	assert.Equal(t, []string{"poison", "d"}, r.gen.took(), "the rest follows in the same run")
	assert.Equal(t, []string{"skipped " + item + " 3"}, r.rows())
	assert.Equal(t, r.ids["d"], r.floor())
	assert.Equal(t, []string{"a", "b", "d"}, r.titles())
	assert.Contains(t, r.log.String(), item+": the local model failed 3 times")
	assert.NotContains(t, r.log.String(), "text poison")
}

// The whole input is done in one run, each half committed by itself.
func TestIdeas01_LocalHalvesOfUnitsCommitInOneRun(t *testing.T) {
	r := newUnitRig(t, "a", "b", "c", "d")
	r.gen.on = func(call int) error {
		switch call {
		case 1:
			return tooLong()
		case 3:
			assert.Equal(t, r.ids["b"], r.floor())
		}
		return nil
	}
	proposed, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, 4, proposed)
	assert.Equal(t, []string{"a b c d", "a b", "c d"}, r.gen.took())
	assert.Equal(t, r.ids["d"], r.floor())
	assert.Contains(t, r.gen.users[2], "] a — e", "the second half sees what the first one added")
	assert.Empty(t, r.rows())
}

func TestIdeas01_CloudConsolidateFailureStillKeepsTheFloor(t *testing.T) {
	r := newUnitRig(t, "a", "poison")
	r.gen.cloud = true
	r.gen.bad["poison"] = errors.New("the reply is not JSON")
	for range 5 {
		_, err := r.run()
		require.Error(t, err)
	}
	assert.Equal(t, slices.Repeat([]string{"a poison"}, 5), r.gen.took())
	assert.Empty(t, r.rows())
	assert.Zero(t, r.floor())
}

func TestIdeas01_ConsolidateWaitCountsNothing(t *testing.T) {
	r := newUnitRig(t, "a", "b")
	r.gen.on = func(call int) error {
		if call == 1 {
			return badReply()
		}
		return &localonly.Waiting{Reason: localonly.ServerDown}
	}
	_, err := r.run()
	assert.True(t, digest.ProviderDeferred(err), "%v", err)
	assert.Empty(t, r.rows())
	assert.Zero(t, r.floor())
}

// Counts left over from the local model change no cloud call.
func TestIdeas01_LeftoverUnitCountsCostNoCloudCall(t *testing.T) {
	r := newUnitRig(t, "poison", "b")
	r.gen.bad["poison"] = badReply()
	_, err := r.run()
	require.Error(t, err)
	r.gen.took()

	r.gen.cloud = true
	clear(r.gen.bad)
	_, err = r.run()
	require.NoError(t, err)
	assert.Equal(t, []string{"poison b"}, r.gen.took())
	assert.Empty(t, r.rows(), "the success clears it")
}

func TestIdeas01_SwitchOffDuringTheThirdUnitFailureSkipsNothing(t *testing.T) {
	r := newUnitRig(t, "poison")
	r.gen.bad["poison"] = badReply()
	for call := range 3 {
		r.gen.on = func(int) error {
			r.gen.cloud = call == 2
			return nil
		}
		_, err := r.run()
		require.Error(t, err)
	}
	assert.Equal(t, []string{fmt.Sprintf("failing stream digest %d 2", r.ids["poison"])}, r.rows())
	assert.Zero(t, r.floor())
}

func TestIdeas01_InventedRefsCountForTheLocalModelOnly(t *testing.T) {
	r := newUnitRig(t, "a")
	r.gen.invent = true
	_, err := r.run()
	require.Error(t, err)
	assert.Len(t, r.rows(), 1)
	assert.Zero(t, r.floor())

	cloud := newUnitRig(t, "a")
	cloud.gen.invent, cloud.gen.cloud = true, true
	_, err = cloud.run()
	require.NoError(t, err)
	assert.Equal(t, cloud.ids["a"], cloud.floor())
}

// The registry in the prompt is no fault of the unit: before a single unit
// counts as too long, the older half of the registry is left out, as often as
// it takes.
func TestIdeas01_LongRegistryIsNoFailureOfTheUnit(t *testing.T) {
	r := newUnitRig(t, "a", "b")
	for i := range 16 {
		id := seedIdeaRow(t, r.d, db.Idea{Kind: "idea", Title: fmt.Sprintf("known-%02d", i), Essence: strings.Repeat("x", 500), Status: "proposed"})
		_, err := r.d.Exec(`UPDATE ideas SET updated_at = ? WHERE id = ?`, fmt.Sprintf("2026-01-%02dT00:00:00Z", i+1), id)
		require.NoError(t, err)
	}
	r.gen.fit = 4000
	proposed, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, 2, proposed)
	assert.Empty(t, r.rows())
	last := r.gen.users[len(r.gen.users)-1]
	assert.Contains(t, last, "known-15", "the newest entries stay")
	assert.NotContains(t, last, "known-00")

	// Once the prompt may leave this Mac, the registry is whole again.
	r.gen.cloud, r.gen.fit = true, 0
	seedStreamDigestIdeas(t, r.d, "gmail", 1, []streamTopic{{Title: "topic", Summary: "s",
		Ideas: []streamCandidate{{Text: "text c", Author: "Ann", Ref: "gmail:1:thr-c"}}}})
	_, err = r.run()
	require.NoError(t, err)
	assert.Contains(t, r.gen.users[len(r.gen.users)-1], "known-00")
}

func TestIdeas01_UnitTooLongByItselfIsSkipped(t *testing.T) {
	r := newUnitRig(t, "long", "b")
	r.gen.bad["long"] = tooLong()
	for range 2 {
		_, err := r.run()
		require.Error(t, err)
		assert.Zero(t, r.floor())
	}
	_, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, r.ids["b"], r.floor())
	assert.Equal(t, []string{"b"}, r.titles())
}
