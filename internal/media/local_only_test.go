package media

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/digest"
)

// sourceGen records the raw sources each image call was tagged with.
type sourceGen struct {
	*pipeGen
	raw [][]digest.RawSource
}

func (g *sourceGen) GenerateWithImage(ctx context.Context, s, u, path, mediaType string) (string, *digest.Usage, error) {
	g.raw = append(g.raw, digest.RawSourcesFor(ctx))
	return g.pipeGen.GenerateWithImage(ctx, s, u, path, mediaType)
}

// confluenceImage records a new image attachment on a synced Confluence page
// and returns its id.
func (c *confEnv) confluenceImage(seed int64) int64 {
	c.t.Helper()
	c.f.page("p1", 1, confMod, "page body")
	c.f.attachment("a1", "p1", "chart.png", "image/png", confMod, noisePNG(c.t, 64, 64, seed))
	c.sync()
	return c.itemID("a1", "image", "attachment:v1")
}

func TestMedia_TickedSourceIsLeftOut(t *testing.T) {
	c := newConfEnv(t)
	gen := &sourceGen{pipeGen: c.gen}
	c.p.Gen = gen
	slack := c.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))
	page := c.confluenceImage(2)
	before := c.row(slack)
	require.Equal(t, "pending", before.Status)
	require.Empty(t, before.KBSource, "a new row has no kb_source: the source comes from parent_kind")

	var hidden []string
	c.p.HiddenParentKinds = func() []string { return hidden }

	hidden = []string{"slack"}
	c.run()
	assert.Equal(t, before, c.row(slack), "a ticked source's image keeps its row as it was")
	assert.Zero(t, c.op.count(), "and is not even downloaded")
	assert.Equal(t, "ok", c.row(page).Status)
	require.Len(t, gen.raw, 1)
	assert.Empty(t, gen.raw[0], "a Confluence image holds nothing raw")
	has, err := c.p.HasPending(context.Background())
	require.NoError(t, err)
	assert.False(t, has, "held images are no work for this cycle")

	hidden = nil
	has, err = c.p.HasPending(context.Background())
	require.NoError(t, err)
	assert.True(t, has)
	c.run()
	assert.Equal(t, "ok", c.row(slack).Status)
	require.Len(t, gen.raw, 2)
	assert.Equal(t, []digest.RawSource{digest.RawSlack}, gen.raw[1])
}

func TestMedia_TickDuringThePassSkipsOnlyThatImage(t *testing.T) {
	c := newConfEnv(t)
	first := c.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))
	second := c.image("1:C1", "1758000001.000100", "F2", noisePNG(t, 64, 64, 2))
	page := c.confluenceImage(3)
	before := c.row(second)

	var hidden []string
	c.p.HiddenParentKinds = func() []string { return hidden }
	// Ticked while the first image is with the model: the rest of the batch
	// is already listed.
	c.gen.afterCall = func() { hidden = []string{"slack"} }

	c.run()

	assert.Equal(t, "ok", c.row(first).Status, "a call already running finishes")
	assert.Equal(t, before, c.row(second))
	var nextTry string
	require.NoError(t, c.d.QueryRow(`SELECT next_try_at FROM media_items WHERE id = ?`, second).Scan(&nextTry))
	assert.Empty(t, nextTry, "the skipped image is not deferred")
	assert.Equal(t, "ok", c.row(page).Status, "the pass goes on with the next image")
	calls, _ := c.gen.calls()
	assert.Equal(t, 2, calls)
	assert.Empty(t, c.tempEntries())
}

// Every value the parent_kind column accepts must say what raw data its
// images are, or a new kind would be classified by accident.
func TestMedia_EveryParentKindIsMapped(t *testing.T) {
	m := regexp.MustCompile(`parent_kind\s+TEXT NOT NULL CHECK \(parent_kind IN \(([^)]*)\)\)`).FindStringSubmatch(db.Schema)
	require.NotNil(t, m, "media_items.parent_kind's CHECK list was not found in the schema")
	var kinds []string
	for _, k := range strings.Split(m[1], ",") {
		kinds = append(kinds, strings.Trim(strings.TrimSpace(k), "'"))
	}
	for _, k := range kinds {
		_, ok := parentKindSources[k]
		assert.True(t, ok, "parent kind %q is not in parentKindSources", k)
	}
	for k := range parentKindSources {
		assert.True(t, slices.Contains(kinds, k), "parentKindSources has %q, which the column refuses", k)
	}

	for k, want := range map[string][]digest.RawSource{
		"slack": {digest.RawSlack}, "gmail": {digest.RawEmail}, "imap": {digest.RawEmail},
		"confluence": nil, "chat": nil, "target": nil,
	} {
		assert.Equal(t, want, parentKindSources[k], k)
	}
}
