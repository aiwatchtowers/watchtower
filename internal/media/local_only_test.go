package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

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
	assert.Empty(t, c.nextTry(second), "the skipped image is not deferred")
	assert.Equal(t, "ok", c.row(page).Status, "the pass goes on with the next image")
	calls, _ := c.gen.calls()
	assert.Equal(t, 2, calls)
	assert.Empty(t, c.tempEntries())
}

// heldGen refuses Slack images the way the guard of ai.local_only does.
type heldGen struct{ *pipeGen }

func (g *heldGen) GenerateWithImage(ctx context.Context, s, u, path, mediaType string) (string, *digest.Usage, error) {
	if slices.Contains(digest.RawSourcesFor(ctx), digest.RawSlack) {
		// It is also a deferral, as the guard's error is.
		return "", nil, fmt.Errorf("%w: %w", digest.ErrImageHeld, digest.ErrAICall)
	}
	return g.pipeGen.GenerateWithImage(ctx, s, u, path, mediaType)
}

func TestMedia_ImageRefusedForItsSourceKeepsItsRow(t *testing.T) {
	c := newConfEnv(t)
	c.p.Gen = &heldGen{c.gen}
	slack := c.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))
	page := c.confluenceImage(2)
	before := c.row(slack)

	c.run()

	assert.Equal(t, before, c.row(slack))
	assert.Empty(t, c.nextTry(slack), "the refused image is not deferred")
	assert.Equal(t, "ok", c.row(page).Status, "images of other sources go on")
}

func TestHiddenKinds(t *testing.T) {
	assert.Empty(t, HiddenKinds(func(digest.RawSource) bool { return false }))
	assert.Equal(t, []string{"gmail", "imap"}, HiddenKinds(func(s digest.RawSource) bool { return s == digest.RawEmail }))
	assert.Equal(t, []string{"gmail", "imap", "slack"}, HiddenKinds(func(digest.RawSource) bool { return true }))
}

// nextTry is when a deferred row is listed again ("" = not deferred).
func (e *env) nextTry(id int64) string {
	e.t.Helper()
	var s string
	require.NoError(e.t, e.d.QueryRow(`SELECT next_try_at FROM media_items WHERE id = ?`, id).Scan(&s))
	return s
}

func TestMedia_TickBeforeAnImageKeepsItsRow(t *testing.T) {
	c := newConfEnv(t)
	first := c.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))
	second := c.image("1:C1", "1758000001.000100", "F2", nil)
	c.op.errs["F2"] = errors.New("connection reset")
	before := c.row(second)
	var hidden []string
	c.p.HiddenParentKinds = func() []string { return hidden }
	c.gen.afterCall = func() { hidden = []string{"slack"} }

	st := c.run()

	assert.Equal(t, "ok", c.row(first).Status)
	assert.Equal(t, before, c.row(second), "no attempt is spent on an image ticked before its turn")
	assert.Empty(t, c.nextTry(second))
	assert.Equal(t, 1, c.op.count(), "it is not even opened")
	assert.Zero(t, st.Failed)
}

// tickOpener runs tick when the image at locator is opened.
type tickOpener struct {
	*fakeOpener
	locator string
	tick    func()
}

func (o tickOpener) Open(ctx context.Context, it db.MediaItem, limit int64) (io.ReadCloser, string, error) {
	if it.Locator == o.locator {
		o.tick()
	}
	return o.fakeOpener.Open(ctx, it, limit)
}

func TestMedia_TickDuringTheDownloadKeepsTheRow(t *testing.T) {
	img := noisePNG(t, 64, 64, 1)
	for name, second := range map[string]struct {
		body    io.Reader
		openErr error
	}{
		"the download fails":      {body: iotest.ErrReader(errors.New("connection reset"))},
		"the image is junk":       {body: bytes.NewReader(solidPNG(t, 8, 8))},
		"the type is unsupported": {body: strings.NewReader("not an image")},
		"the bytes are known":     {body: bytes.NewReader(img)},
		"the image is gone":       {openErr: ErrGone},
		"the image is too large":  {openErr: ErrTooLarge},
		"the source is off":       {openErr: ErrSourceOff},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			var hidden []string
			e.p.HiddenParentKinds = func() []string { return hidden }
			first := e.image("1:C1", "1758000000.000100", "F1", img)
			id := e.image("1:C1", "1758000001.000100", "F2", nil)
			e.op.errs["F2"] = second.openErr
			e.op.read["F2"] = func() io.Reader { return second.body }
			e.p.Openers["slack"] = tickOpener{e.op, "F2", func() { hidden = []string{"slack"} }}
			before := e.row(id)

			st := e.run()

			require.Equal(t, "ok", e.row(first).Status)
			require.Equal(t, 2, e.op.count(), "the tick arrives while the second image is downloaded")
			assert.Equal(t, before, e.row(id))
			assert.Empty(t, e.nextTry(id))
			assert.Equal(t, Stats{Described: 1, InTok: 10, OutTok: 5}, st)
			assert.Empty(t, e.tempEntries())
		})
	}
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
