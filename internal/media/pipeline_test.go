package media

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/harness/copilot"
	"watchtower/internal/kb"
	"watchtower/internal/llmusage"
	"watchtower/internal/providers"
)

// --- fixtures ---------------------------------------------------------------

// pipeGen is a vision-capable generator: GenerateWithImage runs describe
// (default: a fixed description); Generate only counts (the pass makes no
// text call).
type pipeGen struct {
	mu         sync.Mutex
	imageCalls int
	textCalls  int
	describe   func(ctx context.Context, path, mediaType string) (string, error)
	mediaTypes []string
	afterCall  func()
}

func (g *pipeGen) GenerateWithImage(ctx context.Context, _, _, path, mediaType string) (string, *digest.Usage, error) {
	g.mu.Lock()
	g.imageCalls++
	g.mediaTypes = append(g.mediaTypes, mediaType)
	describe, after := g.describe, g.afterCall
	g.mu.Unlock()
	if after != nil {
		defer after()
	}
	if describe != nil {
		out, err := describe(ctx, path, mediaType)
		return out, &digest.Usage{Tokens: llmusage.Tokens{Input: 10, Output: 5}}, err
	}
	return `{"title":"Chart","description":"The image shows a bar chart.","text":"Q3 PROJ-7","keys":["PROJ-7"]}`,
		&digest.Usage{Tokens: llmusage.Tokens{Input: 10, Output: 5}}, nil
}

func (g *pipeGen) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	g.mu.Lock()
	g.textCalls++
	g.mu.Unlock()
	return "", nil, "", errors.New("pipeGen: the pass makes no text call")
}

func (g *pipeGen) calls() (img, text int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.imageCalls, g.textCalls
}

// textOnlyGen takes no images.
type textOnlyGen struct{ g *pipeGen }

func (t textOnlyGen) Generate(ctx context.Context, s, u, id string) (string, *digest.Usage, string, error) {
	return t.g.Generate(ctx, s, u, id)
}

// fakeOpener serves bytes per locator.
type fakeOpener struct {
	mu    sync.Mutex
	data  map[string][]byte
	errs  map[string]error
	read  map[string]func() io.Reader
	opens int
}

func (o *fakeOpener) Open(_ context.Context, it db.MediaItem, _ int64) (io.ReadCloser, string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.opens++
	if err := o.errs[it.Locator]; err != nil {
		return nil, "", err
	}
	if r := o.read[it.Locator]; r != nil {
		return io.NopCloser(r()), it.MediaType, nil
	}
	return io.NopCloser(bytes.NewReader(o.data[it.Locator])), it.MediaType, nil
}

func (o *fakeOpener) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.opens
}

type env struct {
	t   *testing.T
	d   *db.DB
	ws  string
	p   *Pipeline
	gen *pipeGen
	op  *fakeOpener
	log *bytes.Buffer
}

func newEnv(t *testing.T) *env {
	t.Helper()
	d := db.OpenTestDB(t)
	require.NoError(t, d.SetMediaStartAt(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)))
	for _, ch := range []string{"1:C1", "2:C1"} {
		_, err := d.Exec(`INSERT INTO channels (id, name, type) VALUES (?, 'general', 'public')`, ch)
		require.NoError(t, err)
	}
	gen := &pipeGen{}
	op := &fakeOpener{data: map[string][]byte{}, errs: map[string]error{}, read: map[string]func() io.Reader{}}
	ws := t.TempDir()
	buf := &bytes.Buffer{}
	p := &Pipeline{DB: d, Gen: gen, WorkspaceDir: ws, Openers: map[string]Opener{"slack": op},
		Logger: log.New(buf, "", 0)}
	return &env{t: t, d: d, ws: ws, p: p, gen: gen, op: op, log: buf}
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	_, err := e.d.Exec(q, args...)
	require.NoError(e.t, err, q)
}

// msg inserts a Slack message (threadTS "" = top level, no thread).
func (e *env) msg(ch, ts, threadTS string) {
	e.t.Helper()
	var th any
	if threadTS != "" {
		th = threadTS
	}
	e.exec(`INSERT INTO messages (channel_id, ts, user_id, text, thread_ts, permalink) VALUES (?,?,?,?,?,?)`,
		ch, ts, "1:U1", "message "+ts, th, "https://slack.test/"+ts)
}

// add records one item on a fresh Slack message and returns its id.
func (e *env) add(ch, ts string, f db.MediaFound, owner bool) int64 {
	e.t.Helper()
	e.msg(ch, ts, "")
	return e.record(ch, ts, f, owner)
}

func (e *env) record(ch, ts string, f db.MediaFound, owner bool) int64 {
	e.t.Helper()
	p := db.MediaParent{Kind: "slack", SlackChannelID: ch, SlackTS: ts, ContentAt: time.Now(), FromOwner: owner}
	_, err := db.RecordMedia(context.Background(), e.d, p, []db.MediaFound{f})
	require.NoError(e.t, err)
	var id int64
	require.NoError(e.t, e.d.QueryRow(`SELECT id FROM media_items WHERE parent_key = ? AND kind = ? AND locator = ?`,
		p.Key(), f.Kind, f.Locator).Scan(&id))
	return id
}

func (e *env) image(ch, ts, locator string, data []byte) int64 {
	e.t.Helper()
	e.op.data[locator] = data
	return e.add(ch, ts, db.MediaFound{Kind: "image", Locator: locator, MediaType: "image/png"}, false)
}

func (e *env) run() Stats {
	e.t.Helper()
	st, err := e.p.Run(context.Background(), time.Minute)
	require.NoError(e.t, err)
	return st
}

type rowView struct {
	Kind, Status, Error, Title, Body, ImageText, ContentKey, KBSource, KBRef string
	Attempts                                                                 int
}

func (e *env) row(id int64) rowView {
	e.t.Helper()
	var r rowView
	require.NoError(e.t, e.d.QueryRow(`SELECT kind, status, error, title, body, image_text, content_key, kb_source, kb_ref, attempts
		FROM media_items WHERE id = ?`, id).Scan(&r.Kind, &r.Status, &r.Error, &r.Title, &r.Body, &r.ImageText,
		&r.ContentKey, &r.KBSource, &r.KBRef, &r.Attempts))
	return r
}

func (e *env) tempEntries() []string {
	e.t.Helper()
	entries, err := os.ReadDir(tempDir(e.ws))
	require.NoError(e.t, err)
	var names []string
	for _, x := range entries {
		names = append(names, x.Name())
	}
	return names
}

// noisePNG is a w×h PNG of random pixels (well over 2 KiB from 32×32 up).
func noisePNG(t *testing.T, w, h int, seed int64) []byte {
	t.Helper()
	rng := rand.New(rand.NewSource(seed))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = byte(rng.Intn(256))
	}
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, img))
	return b.Bytes()
}

func solidPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < w; i++ {
		for j := 0; j < h; j++ {
			img.Set(i, j, color.RGBA{200, 10, 10, 255})
		}
	}
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, img))
	return b.Bytes()
}

func noiseJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	rng := rand.New(rand.NewSource(9))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = byte(rng.Intn(256))
	}
	var b bytes.Buffer
	require.NoError(t, jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}))
	return b.Bytes()
}

// stubSips points sipsPath at a script that copies out (a JPEG) to the
// --out path and logs its args; returns the log path.
func stubSips(t *testing.T, out []byte) string {
	t.Helper()
	dir := t.TempDir()
	fixture := filepath.Join(dir, "out.jpg")
	require.NoError(t, os.WriteFile(fixture, out, 0o600))
	logPath := filepath.Join(dir, "calls.log")
	script := filepath.Join(dir, "sips")
	body := "#!/bin/sh\necho \"$*\" >> '" + logPath + "'\nfor a; do last=$a; done\ncp '" + fixture + "' \"$last\"\n"
	require.NoError(t, os.WriteFile(script, []byte(body), 0o700))
	prev := sipsPath
	sipsPath = script
	t.Cleanup(func() { sipsPath = prev })
	return logPath
}

func readLog(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	require.NoError(t, err)
	return string(b)
}

// --- the pass ---------------------------------------------------------------

func TestPipeline_DescribesImageAndCopiesDuplicate(t *testing.T) {
	e := newEnv(t)
	img := noisePNG(t, 64, 64, 1)
	a := e.image("1:C1", "1758000000.000100", "F1", img)
	b := e.image("1:C1", "1758090000.000200", "F2", img)

	st := e.run()

	imgCalls, _ := e.gen.calls()
	assert.Equal(t, 1, imgCalls, "the same bytes are described once")
	assert.Equal(t, 1, st.Described)
	assert.Equal(t, 1, st.Copied)
	assert.Equal(t, 10, st.InTok)
	for _, id := range []int64{a, b} {
		r := e.row(id)
		assert.Equal(t, "ok", r.Status)
		assert.Equal(t, "Chart", r.Title)
		assert.Equal(t, "The image shows a bar chart.", r.Body)
		assert.Equal(t, "Q3 PROJ-7", r.ImageText)
		assert.True(t, strings.HasPrefix(r.ContentKey, "sha256:"))
		assert.Equal(t, "slack", r.KBSource)
		assert.NotEmpty(t, r.KBRef)
		assert.Empty(t, r.Error)
	}
	assert.NotEqual(t, e.row(a).KBRef, e.row(b).KBRef, "the copy computes its own parent's document")
	assert.Empty(t, e.tempEntries())
}

func TestPipeline_NoVisionMarksUnavailableWithoutOpening(t *testing.T) {
	e := newEnv(t)
	e.p.Gen = textOnlyGen{e.gen}
	id := e.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))

	st := e.run()

	assert.Equal(t, "unavailable", e.row(id).Status)
	assert.Equal(t, 1, st.Unavailable)
	assert.Zero(t, e.op.count(), "no download without a vision-capable provider")
	assert.Empty(t, e.tempEntries())

	e.run()
	assert.Zero(t, e.op.count(), "an unavailable row is not listed again while there is no vision")
}

func TestPipeline_UnavailableRetriedWhenVisionArrives(t *testing.T) {
	e := newEnv(t)
	e.p.Gen = textOnlyGen{e.gen}
	id := e.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))
	e.run()
	require.Equal(t, "unavailable", e.row(id).Status)

	e.p.Gen = e.gen
	e.run()

	assert.Equal(t, "ok", e.row(id).Status)
	assert.Equal(t, 1, e.op.count())
}

func heicBytes() []byte {
	b := append([]byte{0, 0, 0, 0x18}, []byte("ftypheic")...)
	return append(b, bytes.Repeat([]byte{7}, 4096)...)
}

func TestPipeline_JunkAndTypes(t *testing.T) {
	e := newEnv(t)
	sipsLog := stubSips(t, noiseJPEG(t, 64, 64))
	pixel := e.image("1:C1", "1758000000.000100", "pixel", solidPNG(t, 1, 1))
	small := e.image("1:C1", "1758000000.000200", "small", solidPNG(t, 40, 40))
	require.Less(t, len(solidPNG(t, 40, 40)), 2<<10)
	svg := e.image("1:C1", "1758000000.000300", "svg",
		[]byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg">`+strings.Repeat("<rect/>", 600)+`</svg>`))
	heic := e.image("1:C1", "1758000000.000400", "heic", heicBytes())

	st := e.run()

	assert.Equal(t, "skipped_junk", e.row(pixel).Status)
	assert.Equal(t, "skipped_junk", e.row(small).Status)
	assert.Equal(t, "skipped_type", e.row(svg).Status)
	assert.Equal(t, "ok", e.row(heic).Status)
	assert.Equal(t, 3, st.Skipped)
	assert.Equal(t, []string{"image/jpeg"}, e.gen.mediaTypes, "the HEIC is sent as the converted JPEG")
	assert.Contains(t, readLog(t, sipsLog), "-s format jpeg")
	assert.Empty(t, e.tempEntries())
}

func TestPipeline_DownscalesOversized(t *testing.T) {
	e := newEnv(t)
	sipsLog := stubSips(t, noiseJPEG(t, 64, 64))
	wide := e.image("1:C1", "1758000000.000100", "wide", noisePNG(t, 8100, 20, 3))

	e.run()

	assert.Equal(t, "ok", e.row(wide).Status)
	assert.Contains(t, readLog(t, sipsLog), "-s format jpeg -Z 2048")
	assert.Equal(t, []string{"image/jpeg"}, e.gen.mediaTypes)
}

func TestPipeline_TooLargeAndGone(t *testing.T) {
	e := newEnv(t)
	big := e.image("1:C1", "1758000000.000100", "big", nil)
	e.op.errs["big"] = ErrTooLarge
	gone := e.image("1:C1", "1758000000.000200", "gone", nil)
	e.op.errs["gone"] = ErrGone
	stream := e.image("1:C1", "1758000000.000300", "stream", nil)
	e.op.read["stream"] = func() io.Reader { return io.LimitReader(zeroReader{}, maxMediaDownload+1) }

	e.run()

	assert.Equal(t, "too_large", e.row(big).Status)
	assert.Equal(t, "unreachable", e.row(gone).Status)
	assert.Equal(t, "not_found", e.row(gone).Error)
	assert.Equal(t, "too_large", e.row(stream).Status, "a body over the cap is refused even when the opener did not know the size")
	img, _ := e.gen.calls()
	assert.Zero(t, img)
	assert.Empty(t, e.tempEntries())
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestPipeline_FailsAfterThreeAttempts(t *testing.T) {
	e := newEnv(t)
	id := e.image("1:C1", "1758000000.000100", "F1", nil)
	e.op.errs["F1"] = errors.New("connection reset")

	for i := 1; i <= 3; i++ {
		st := e.run()
		assert.Equal(t, 1, st.Failed)
		assert.Equal(t, i, e.row(id).Attempts)
	}
	assert.Equal(t, "failed", e.row(id).Status)
	assert.Equal(t, "other", e.row(id).Error)

	e.run()
	assert.Equal(t, 3, e.op.count(), "a failed row is never listed again")
}

func TestPipeline_TempFilesRemovedOnEveryPath(t *testing.T) {
	e := newEnv(t)
	var sawFile atomic.Bool
	e.gen.describe = func(_ context.Context, path, _ string) (string, error) {
		if _, err := os.Stat(path); err == nil && strings.HasPrefix(path, tempDir(e.ws)) {
			sawFile.Store(true)
		}
		e.gen.mu.Lock()
		n := e.gen.imageCalls
		e.gen.mu.Unlock()
		if n == 2 {
			panic("describer blew up")
		}
		return `{"title":"T","description":"The image shows a thing.","text":"","keys":[]}`, nil
	}
	ok := e.image("1:C1", "1758000000.000100", "ok", noisePNG(t, 64, 64, 1))
	broken := e.image("1:C1", "1758000000.000200", "broken", nil)
	e.op.read["broken"] = func() io.Reader {
		return io.MultiReader(bytes.NewReader(noisePNG(t, 64, 64, 2)[:3000]), errReader{})
	}
	panicky := e.image("1:C1", "1758000000.000300", "panic", noisePNG(t, 64, 64, 3))

	st := e.run()

	assert.True(t, sawFile.Load(), "the image is sent from the temp dir")
	assert.Equal(t, "ok", e.row(ok).Status)
	assert.Equal(t, 1, e.row(broken).Attempts)
	assert.Equal(t, 1, e.row(panicky).Attempts, "a panicking describer is a failed attempt")
	assert.Equal(t, "model_error", e.row(panicky).Error)
	assert.Equal(t, 2, st.Failed)
	assert.Empty(t, e.tempEntries(), "no temp file survives success, error or panic")
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("stream broke") }

func TestPipeline_SweepsStaleTempFiles(t *testing.T) {
	e := newEnv(t)
	dir := tempDir(e.ws)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	old := filepath.Join(dir, "media-old")
	fresh := filepath.Join(dir, "media-fresh")
	oldDir := filepath.Join(dir, "media-call-old")
	other := filepath.Join(dir, "keep-me")
	for _, f := range []string{old, fresh, other} {
		require.NoError(t, os.WriteFile(f, []byte("x"), 0o600))
	}
	require.NoError(t, os.Mkdir(oldDir, 0o700))
	past := time.Now().Add(-11 * time.Minute)
	for _, f := range []string{old, other, oldDir} {
		require.NoError(t, os.Chtimes(f, past, past))
	}

	e.run()

	assert.NoFileExists(t, old)
	assert.NoDirExists(t, oldDir)
	assert.FileExists(t, fresh)
	assert.FileExists(t, other, "only media-* entries are swept")
	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

// On synctest's clock: the describe deadline passes in virtual time.
func TestPipeline_HungDescriberCutAtDeadline(t *testing.T) {
	e := newEnv(t)
	prev := describeTimeout
	describeTimeout = 50 * time.Millisecond
	t.Cleanup(func() { describeTimeout = prev })
	id := e.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))

	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release) // lets the abandoned describe call end with the bubble
		e.gen.describe = func(context.Context, string, string) (string, error) {
			<-release // ignores ctx
			return "", errors.New("released")
		}
		st, _ := e.p.Run(context.Background(), time.Minute)
		assert.Equal(t, 1, st.Failed)
	})
	r := e.row(id)
	assert.Equal(t, 1, r.Attempts)
	assert.Equal(t, "timeout", r.Error)
	assert.Equal(t, "pending", r.Status)
}

// fakeClock advances by step on each describe call.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestPipeline_BudgetStopsNewItems(t *testing.T) {
	e := newEnv(t)
	clock := &fakeClock{now: time.Now()}
	e.p.Now = clock.Now
	e.gen.afterCall = func() { clock.advance(time.Minute) }
	a := e.image("1:C1", "1758000000.000100", "A", noisePNG(t, 64, 64, 1))
	b := e.image("1:C1", "1758000000.000200", "B", noisePNG(t, 64, 64, 2))

	st, err := e.p.Run(context.Background(), 30*time.Second)
	require.NoError(t, err)

	assert.True(t, st.Incomplete)
	assert.Equal(t, "ok", e.row(a).Status, "the started item finishes")
	assert.Equal(t, "pending", e.row(b).Status)
}

func TestPipeline_OwnerItemsFirst(t *testing.T) {
	e := newEnv(t)
	prev := mediaBatch
	mediaBatch = 1
	t.Cleanup(func() { mediaBatch = prev })
	clock := &fakeClock{now: time.Now()}
	e.p.Now = clock.Now
	e.gen.afterCall = func() { clock.advance(time.Minute) }
	other := e.image("1:C1", "1758000000.000100", "other", noisePNG(t, 64, 64, 1))
	e.op.data["mine"] = noisePNG(t, 64, 64, 2)
	e.msg("1:C1", "1758000000.000200", "")
	mine := e.record("1:C1", "1758000000.000200", db.MediaFound{Kind: "image", Locator: "mine", MediaType: "image/png"}, true)
	require.Greater(t, mine, other)

	st, err := e.p.Run(context.Background(), 30*time.Second)
	require.NoError(t, err)

	assert.True(t, st.Incomplete)
	assert.Equal(t, "ok", e.row(mine).Status, "the owner's newer item goes first")
	assert.Equal(t, "pending", e.row(other).Status)
}

func TestPipeline_BelowStartMarkNeverTouched(t *testing.T) {
	e := newEnv(t)
	id := e.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))
	require.NoError(t, e.d.SetMediaStartAt(time.Now().Add(time.Hour)))

	e.run()

	r := e.row(id)
	assert.Equal(t, "pending", r.Status)
	assert.Zero(t, r.Attempts)
	assert.Zero(t, e.op.count())
}

func TestPipeline_DedupeScopedByAccount(t *testing.T) {
	e := newEnv(t)
	img := noisePNG(t, 64, 64, 1)
	a1 := e.image("1:C1", "1758000000.000100", "F1", img)
	a2 := e.image("2:C1", "1758000000.000100", "F1", img)
	a1copy := e.image("1:C1", "1758200000.000100", "F2", img)

	st := e.run()

	imgCalls, _ := e.gen.calls()
	assert.Equal(t, 2, imgCalls, "bytes seen in another account are described again")
	assert.Equal(t, 1, st.Copied)
	for _, id := range []int64{a1, a2, a1copy} {
		assert.Equal(t, "ok", e.row(id).Status)
		assert.Empty(t, e.row(id).Error)
	}
	assert.NotEqual(t, e.row(a1).KBRef, e.row(a1copy).KBRef)
	assert.True(t, strings.HasPrefix(e.row(a2).KBRef, "2:C1") || strings.Contains(e.row(a2).KBRef, "2:C1"))
}

func TestPipeline_StoresOnlyErrorClass(t *testing.T) {
	e := newEnv(t)
	id := e.image("1:C1", "1758000000.000100", "F1", nil)
	e.op.errs["F1"] = errors.New("GET https://x.example/?token=s3cret: connection reset")

	e.run()

	r := e.row(id)
	assert.Equal(t, "other", r.Error)
	rows, err := e.d.Query(`SELECT * FROM media_items WHERE id = ?`, id)
	require.NoError(t, err)
	defer rows.Close()
	cols, err := rows.Columns()
	require.NoError(t, err)
	require.True(t, rows.Next())
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	require.NoError(t, rows.Scan(ptrs...))
	for i, v := range vals {
		assert.NotContains(t, fmt.Sprint(v), "s3cret", "column %s", cols[i])
		if b, ok := v.([]byte); ok {
			assert.NotContains(t, string(b), "s3cret", "column %s", cols[i])
		}
	}
	assert.NotContains(t, e.log.String(), "s3cret", "the log cuts the query")
	assert.Contains(t, e.log.String(), "https://x.example/")
}

func TestPipeline_ShutdownSpendsNoAttempt(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	e.gen.describe = func(context.Context, string, string) (string, error) {
		cancel()
		return "", context.Canceled
	}
	id := e.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))

	_, err := e.p.Run(ctx, time.Minute)

	assert.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, e.row(id).Attempts)
	assert.Equal(t, "pending", e.row(id).Status)
}

// TestKB01_PromotedParentRedoEqualsReindex: a top-level message's image is
// described into the day document; the message gains a reply (it now
// renders into its thread document); the description is redone. The pass
// stores the parent's current document, so the incremental index equals a
// from-scratch rebuild and the old description is gone everywhere.
func TestKB01_PromotedParentRedoEqualsReindex(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	root := "1758000000.000100"
	id := e.image("1:C1", root, "F1", noisePNG(t, 64, 64, 1))
	e.gen.describe = func(context.Context, string, string) (string, error) {
		return `{"title":"Chart","description":"первое описание скриншота","text":"","keys":[]}`, nil
	}
	e.run()
	dayRef := e.row(id).KBRef
	require.NotEmpty(t, dayRef)
	_, err := kb.Run(ctx, e.d, kb.Options{Now: now})
	require.NoError(t, err)
	require.Contains(t, dumpKB(t, e.d), "первое описание скриншота")

	// Promotion: the root becomes a thread root and gains a reply.
	e.exec(`UPDATE messages SET thread_ts = ts WHERE channel_id = '1:C1' AND ts = ?`, root)
	e.msg("1:C1", "1758000100.000200", root)
	_, err = kb.Run(ctx, e.d, kb.Options{Now: now.Add(time.Hour)})
	require.NoError(t, err)

	// Redo: the row goes back to pending and is described again.
	e.exec(`UPDATE media_items SET status = 'pending' WHERE id = ?`, id)
	e.gen.describe = func(context.Context, string, string) (string, error) {
		return `{"title":"Chart","description":"второе описание скриншота","text":"","keys":[]}`, nil
	}
	e.run()
	r := e.row(id)
	require.Equal(t, "ok", r.Status)
	assert.NotEqual(t, dayRef, r.KBRef, "the parent's current (thread) document is stored")
	src, ref, err := kb.MediaParentRef(ctx, e.d, db.MediaItem{ID: id, ParentKind: "slack", SlackChannelID: "1:C1", SlackTS: root})
	require.NoError(t, err)
	assert.Equal(t, src+"|"+ref, r.KBSource+"|"+r.KBRef)

	later := now.Add(2 * time.Hour)
	_, err = kb.Run(ctx, e.d, kb.Options{Now: later})
	require.NoError(t, err)
	incremental := dumpKB(t, e.d)
	assert.Contains(t, incremental, "второе описание скриншота")
	assert.NotContains(t, incremental, "первое описание скриншота")

	_, err = kb.Reindex(ctx, e.d, nil, later)
	require.NoError(t, err)
	assert.Equal(t, incremental, dumpKB(t, e.d), "incremental indexing equals a from-scratch rebuild")
}

func dumpKB(t *testing.T, d *db.DB) string {
	t.Helper()
	var b strings.Builder
	for _, q := range []string{
		`SELECT id || '|' || source || '|' || title || '|' || content_hash || '|' || chunk_count FROM kb_documents WHERE source <> 'guide' ORDER BY id`,
		`SELECT c.doc_id || '|' || c.idx || '|' || c.body FROM kb_chunks c JOIN kb_documents k ON k.id = c.doc_id WHERE k.source <> 'guide' ORDER BY c.doc_id, c.idx`,
	} {
		func() {
			rows, err := d.Query(q)
			require.NoError(t, err)
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var s string
				require.NoError(t, rows.Scan(&s))
				b.WriteString(s + "\n")
			}
			require.NoError(t, rows.Err())
		}()
		b.WriteString("--\n")
	}
	return b.String()
}

// --- local opener -----------------------------------------------------------

func localRoots(t *testing.T) (root string, o LocalOpener) {
	t.Helper()
	ws := t.TempDir()
	root = filepath.Join(ws, "chat_files")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "conversations", "1"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(ws, "project_files"), 0o700))
	return root, LocalOpener{Roots: []string{root, filepath.Join(ws, "project_files")}}
}

func openLocal(o LocalOpener, path string) (io.ReadCloser, error) {
	rc, _, err := o.Open(context.Background(), db.MediaItem{Locator: path, MediaType: "image/png"}, maxMediaDownload)
	return rc, err
}

func TestLocalOpener_RefusesOutsideRoots(t *testing.T) {
	root, o := localRoots(t)
	inside := filepath.Join(root, "conversations", "1", "a.png")
	require.NoError(t, os.WriteFile(inside, []byte("png bytes"), 0o600))
	rc, err := openLocal(o, inside)
	require.NoError(t, err)
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	assert.Equal(t, "png bytes", string(b))

	outside := filepath.Join(t.TempDir(), "secret.png")
	require.NoError(t, os.WriteFile(outside, []byte("secret"), 0o600))
	link := filepath.Join(root, "conversations", "1", "link.png")
	require.NoError(t, os.Symlink(outside, link))
	_, err = openLocal(o, link)
	assert.ErrorIs(t, err, ErrGone)
	_, err = openLocal(o, outside)
	assert.ErrorIs(t, err, ErrGone)
	_, err = openLocal(o, filepath.Join(root, "..", "chat_files_evil", "x.png"))
	assert.ErrorIs(t, err, ErrGone)
	_, err = openLocal(o, "conversations/1/a.png")
	assert.ErrorIs(t, err, ErrGone, "a relative locator is refused")
	_, err = openLocal(o, root)
	assert.ErrorIs(t, err, ErrGone, "the root itself is no file")
}

func TestLocalOpener_NoFollowRegularOnly(t *testing.T) {
	root, o := localRoots(t)
	fifo := filepath.Join(root, "conversations", "1", "pipe.png")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	done := make(chan error, 1)
	go func() { _, err := openLocal(o, fifo); done <- err }()
	err := <-done
	assert.ErrorIs(t, err, ErrGone)

	_, err = openLocal(o, filepath.Join(root, "conversations"))
	assert.ErrorIs(t, err, ErrGone, "a directory is no regular file")

	// A symlink swapped in after the root check is refused by O_NOFOLLOW.
	file := filepath.Join(root, "conversations", "1", "b.png")
	require.NoError(t, os.WriteFile(file, []byte("ok"), 0o600))
	outside := filepath.Join(t.TempDir(), "secret.png")
	require.NoError(t, os.WriteFile(outside, []byte("secret"), 0o600))
	beforeLocalOpen = func(path string) {
		_ = os.Remove(path)
		_ = os.Symlink(outside, path)
	}
	t.Cleanup(func() { beforeLocalOpen = nil })
	_, err = openLocal(o, file)
	assert.ErrorIs(t, err, ErrGone)
}

func TestLocalOpener_TooLarge(t *testing.T) {
	root, o := localRoots(t)
	file := filepath.Join(root, "conversations", "1", "c.png")
	require.NoError(t, os.WriteFile(file, make([]byte, 100), 0o600))
	_, _, err := o.Open(context.Background(), db.MediaItem{Locator: file}, 99)
	assert.ErrorIs(t, err, ErrTooLarge)
}

// --- sips, sniffing, policy, classes ----------------------------------------

// A run ended under it kills sips's whole process group. The stub tells the
// test it is ready over a FIFO it holds open as fd 3, and so does the sleep it
// forks: the test cancels only once the stub is ready, and the FIFO's EOF is
// the proof both processes are gone — process events, no clock.
func TestRunSips_CancelKillsGroup(t *testing.T) {
	prevPath := sipsPath
	t.Cleanup(func() { sipsPath = prevPath })
	dir := t.TempDir()
	fifo := filepath.Join(dir, "ready")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	script := filepath.Join(dir, "sips")
	body := "#!/bin/sh\nexec 3>'" + fifo + "'\nsleep 3600 &\nfor a; do last=$a; done\n" +
		"echo partial > \"$last\"\necho \"ready $$\" >&3\nwait\n"
	require.NoError(t, os.WriteFile(script, []byte(body), 0o700))
	sipsPath = script
	work := filepath.Join(dir, "work")
	require.NoError(t, os.Mkdir(work, 0o700))
	in := filepath.Join(work, "media-in")
	require.NoError(t, os.WriteFile(in, []byte("x"), 0o600))

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := runSips(ctx, in, "-s", "format", "jpeg")
		done <- result{out, err}
	}()

	f, err := os.Open(fifo) // returns once the stub has opened its end
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	ready := bufio.NewReader(f)
	line, err := ready.ReadString('\n')
	require.NoError(t, err)
	pidText, ok := strings.CutPrefix(strings.TrimSpace(line), "ready ")
	require.True(t, ok, "ready line %q", line)
	pid, err := strconv.Atoi(pidText)
	require.NoError(t, err)
	require.Greater(t, pid, 1)
	// Whatever the run under test does, the stub's group (sips runs in its
	// own) never outlives the test.
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })

	cancel()
	res := <-done
	require.Error(t, res.err)
	assert.Empty(t, res.out)
	assert.Equal(t, "convert_failed", ClassifyError(res.err))
	entries, err := os.ReadDir(work)
	require.NoError(t, err)
	require.Len(t, entries, 1, "the partial output file is removed, never reused")
	assert.Equal(t, "media-in", entries[0].Name())

	// EOF only once every holder of fd 3 — the stub and the sleep it forked
	// — has exited; a sleep left alive would hold this read past the
	// package's go test timeout.
	rest, err := io.ReadAll(ready)
	require.NoError(t, err)
	assert.Empty(t, rest)
}

// sipsTimeout bounds every run: one already past its deadline never starts.
func TestRunSips_TimeoutBoundsTheRun(t *testing.T) {
	prevPath, prevTimeout := sipsPath, sipsTimeout
	t.Cleanup(func() { sipsPath, sipsTimeout = prevPath, prevTimeout })
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	script := filepath.Join(dir, "sips")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\n: > '"+ran+"'\n"), 0o700))
	sipsPath, sipsTimeout = script, -time.Second
	in := filepath.Join(dir, "media-in")
	require.NoError(t, os.WriteFile(in, []byte("x"), 0o600))

	out, err := runSips(context.Background(), in, "-s", "format", "jpeg")

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Empty(t, out)
	assert.Equal(t, "convert_failed", ClassifyError(err))
	assert.NoFileExists(t, ran, "a run past sipsTimeout never starts")
}

// hugePNG is a PNG signature and IHDR declaring w×h, then filler and no
// image data at all.
func hugePNG(w, h uint32) []byte {
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 6 // 8-bit RGBA
	_ = binary.Write(&b, binary.BigEndian, uint32(len(ihdr)))
	chunk := append([]byte("IHDR"), ihdr...)
	b.Write(chunk)
	_ = binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	b.Write(bytes.Repeat([]byte{0}, 4096))
	return b.Bytes()
}

func TestSniff_HeadersOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "media-huge")
	require.NoError(t, os.WriteFile(path, hugePNG(100000, 100000), 0o600))
	mt, w, h, err := sniffImage(path)
	require.NoError(t, err)
	assert.Equal(t, "image/png", mt)
	assert.Equal(t, 100000, w)
	assert.Equal(t, 100000, h)

	e := newEnv(t)
	sipsLog := stubSips(t, noiseJPEG(t, 64, 64))
	id := e.image("1:C1", "1758000000.000100", "huge", hugePNG(100000, 100000))
	e.run()
	assert.Equal(t, "too_large", e.row(id).Status)
	assert.Empty(t, readLog(t, sipsLog), "a decompression bomb is never handed to sips")
}

func TestSniff_Types(t *testing.T) {
	webpVP8X := append([]byte("RIFF\x00\x00\x00\x00WEBPVP8X"), make([]byte, 14)...)
	webpVP8X[24], webpVP8X[27] = 99, 49 // 100×50
	for _, c := range []struct {
		name string
		head []byte
		want string
	}{
		{"png", noisePNG(t, 2, 2, 1), "image/png"},
		{"jpeg", noiseJPEG(t, 8, 8), "image/jpeg"},
		{"webp", webpVP8X, "image/webp"},
		{"heic", heicBytes(), "image/heic"},
		{"tiff", []byte("II*\x00rest"), "image/tiff"},
		{"svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), ""},
		{"pdf", []byte("%PDF-1.7"), ""},
	} {
		assert.Equal(t, c.want, sniffType(c.head), c.name)
	}
	w, h, ok := webpSize(webpVP8X)
	assert.True(t, ok)
	assert.Equal(t, []int{100, 50}, []int{w, h})
}

func TestClassifyError(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{context.DeadlineExceeded, "timeout"},
		{fmt.Errorf("x: %w", context.Canceled), "canceled"},
		{ErrGone, "not_found"},
		{ErrTooLarge, "too_large"},
		{modelError{ErrBadOutput}, "bad_output"},
		{modelError{errors.New("exit 1")}, "model_error"},
		{modelError{context.DeadlineExceeded}, "timeout"},
		{convertError{context.DeadlineExceeded}, "convert_failed"},
		{openError{errors.New("disk full")}, "open_failed"},
		{errors.New("whatever"), "other"},
	} {
		got := ClassifyError(c.err)
		assert.Equal(t, c.want, got, c.err.Error())
		assert.Contains(t, ErrorClasses, got)
	}
	assert.Equal(t, "GET https://x.example/a?… boom", redactURLs("GET https://x.example/a?token=s3cret#f: boom"))
}

// fakeResolver answers every item with target/err.
type fakeResolver struct {
	target *db.MediaItem
	err    error
}

func (f fakeResolver) Resolve(context.Context, db.MediaItem) (*db.MediaItem, error) {
	return f.target, f.err
}

func TestPipeline_Resolver(t *testing.T) {
	for _, c := range []struct {
		name            string
		res             fakeResolver
		status, errCls  string
		attempts, opens int
		described       bool
	}{
		{name: "nil target opens as usual", status: "ok", opens: 1, described: true},
		{name: "ok target copied", res: fakeResolver{target: &db.MediaItem{Status: "ok", ContentKey: "sha256:abc",
			Title: "Diagram", Body: "The image shows a flow.", ImageText: "A -> B", Keys: []string{}}}, status: "ok"},
		{name: "pending target waits", res: fakeResolver{target: &db.MediaItem{Status: "pending"}}, status: "pending"},
		{name: "unavailable target waits", res: fakeResolver{target: &db.MediaItem{Status: "unavailable"}}, status: "pending"},
		{name: "failed target unreachable", res: fakeResolver{target: &db.MediaItem{Status: "failed"}}, status: "unreachable", errCls: "not_found"},
		{name: "gone unreachable", res: fakeResolver{err: ErrGone}, status: "unreachable", errCls: "not_found"},
		{name: "other error is an attempt", res: fakeResolver{err: errors.New("db busy")}, status: "pending", errCls: "other", attempts: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.p.Resolvers = map[string]Resolver{"slack": c.res}
			id := e.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))

			e.run()

			r := e.row(id)
			assert.Equal(t, c.status, r.Status)
			assert.Equal(t, c.errCls, r.Error)
			assert.Equal(t, c.attempts, r.Attempts)
			assert.Equal(t, c.opens, e.op.count())
			img, _ := e.gen.calls()
			assert.Equal(t, c.described, img == 1)
			if c.res.target != nil && c.res.target.Status == "ok" {
				assert.Equal(t, "sha256:abc", r.ContentKey, "the copy carries the target's content key")
				assert.Equal(t, "The image shows a flow.", r.Body)
				assert.Equal(t, "A -> B", r.ImageText)
				assert.NotEmpty(t, r.KBRef, "the copy computes its own parent's document")
			}
		})
	}
}

func TestPipeline_NonOKStoresNoKBRef(t *testing.T) {
	e := newEnv(t)
	gone := e.image("1:C1", "1758000000.000100", "gone", nil)
	e.op.errs["gone"] = ErrGone
	junk := e.image("1:C1", "1758000000.000200", "junk", solidPNG(t, 1, 1))

	e.run()

	for _, id := range []int64{gone, junk} {
		r := e.row(id)
		assert.NotEqual(t, "ok", r.Status)
		assert.Empty(t, r.KBRef)
		assert.Empty(t, r.KBSource)
	}
}

func TestPipeline_HEICJunkJudgesOriginalSize(t *testing.T) {
	e := newEnv(t)
	stubSips(t, noiseJPEG(t, 64, 64)) // the converted JPEG is well over 2 KiB
	tiny := append([]byte{0, 0, 0, 0x18}, []byte("ftypheic")...)
	tiny = append(tiny, bytes.Repeat([]byte{7}, 1000)...)
	id := e.image("1:C1", "1758000000.000100", "tiny", tiny)

	e.run()

	assert.Equal(t, "skipped_junk", e.row(id).Status)
	img, _ := e.gen.calls()
	assert.Zero(t, img)
}

func TestPipeline_OpenerPanicIsAFailedAttempt(t *testing.T) {
	e := newEnv(t)
	id := e.image("1:C1", "1758000000.000100", "F1", nil)
	e.op.read["F1"] = func() io.Reader { return panicReader{} }

	st := e.run()

	r := e.row(id)
	assert.Equal(t, "pending", r.Status)
	assert.Equal(t, 1, r.Attempts)
	assert.Equal(t, "other", r.Error)
	assert.Equal(t, 1, st.Failed)
	assert.Empty(t, e.tempEntries(), "the temp file is removed after the panic")
}

type panicReader struct{}

func (panicReader) Read([]byte) (int, error) { panic("opener blew up") }

func TestPipeline_AfterDescribedHooks(t *testing.T) {
	e := newEnv(t)
	var seen []db.MediaItem
	e.p.AfterDescribed = []func(context.Context, db.MediaItem) error{
		func(_ context.Context, it db.MediaItem) error { seen = append(seen, it); return nil },
		func(context.Context, db.MediaItem) error { return errors.New("hook failed") },
	}
	ok := e.image("1:C1", "1758000000.000100", "ok", noisePNG(t, 64, 64, 1))
	e.image("1:C1", "1758000000.000200", "junk", solidPNG(t, 1, 1))

	e.run()

	require.Len(t, seen, 1, "hooks run for ok results only")
	got := seen[0]
	assert.Equal(t, ok, got.ID)
	assert.Equal(t, "ok", got.Status)
	assert.Equal(t, "Q3 PROJ-7", got.ImageText)
	assert.Equal(t, []string{"PROJ-7"}, got.Keys)
	assert.Equal(t, e.row(ok).KBRef, got.KBRef)
	assert.True(t, strings.HasPrefix(got.ContentKey, "sha256:"))
	assert.Contains(t, e.log.String(), "hook failed", "a hook error is logged")
	assert.Equal(t, "ok", e.row(ok).Status, "a hook error changes nothing stored")
}

func TestPipeline_HasPending(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	has, err := e.p.HasPending(ctx)
	require.NoError(t, err)
	assert.False(t, has)

	e.p.Gen = textOnlyGen{e.gen}
	id := e.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))
	has, err = e.p.HasPending(ctx)
	require.NoError(t, err)
	assert.True(t, has)

	e.run()
	require.Equal(t, "unavailable", e.row(id).Status)
	has, err = e.p.HasPending(ctx)
	require.NoError(t, err)
	assert.False(t, has, "an unavailable image waits while there is no vision")

	e.p.Gen = e.gen
	has, err = e.p.HasPending(ctx)
	require.NoError(t, err)
	assert.True(t, has, "it is pending work once vision is configured")
}

// A result write that fails is a failed attempt: the row cannot stay
// pending and be worked again forever.
func TestPipeline_FinishFailureCountsAnAttempt(t *testing.T) {
	e := newEnv(t)
	id := e.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))
	e.exec(`CREATE TRIGGER refuse_ok BEFORE UPDATE OF status ON media_items WHEN NEW.status = 'ok'
		BEGIN SELECT RAISE(ABORT, 'refused'); END`)

	st := e.run()

	r := e.row(id)
	assert.Equal(t, 1, r.Attempts)
	assert.Equal(t, "other", r.Error)
	assert.Equal(t, "pending", r.Status)
	assert.Equal(t, 1, st.Failed)
}

// installationFault is a harness module's failure that hits every image call
// alike, as the pipeline's bounded generator returns it.
func installationFault(t *testing.T) error {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "copilot")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\nexit 1\n"), 0o700))
	cfg := &config.Config{Agents: map[string]config.AgentConfig{"copilot": {Path: bin}}}
	image := filepath.Join(t.TempDir(), "x.png")
	require.NoError(t, os.WriteFile(image, noisePNG(t, 8, 8, 1), 0o600))
	gen, ok := digest.ImageCapable(digest.WithCallTimeout(copilot.NewGenerator("", "", cfg), time.Minute), context.Background())
	require.True(t, ok)
	_, _, err := gen.GenerateWithImage(digest.WithWorkDir(context.Background(), t.TempDir()), "s", "u", image, "image/png")
	require.ErrorIs(t, err, copilot.ErrIsolationUnavailable)
	return err
}

// A model call that failed for a reason outside the item (the provider
// down, the CLI missing, the process killed) spends no attempt and ends the
// run; a malformed reply and a per-item timeout still count.
func TestPipeline_ModelUnavailableSpendsNoAttempt(t *testing.T) {
	noPrivateHome := installationFault(t)
	for _, c := range []struct {
		name string
		err  error
	}{
		{"transport", digest.WithCause(errors.New("API Error: Connection error"), digest.ErrAICall)},
		{"cli not found", &exec.Error{Name: "claude", Err: exec.ErrNotFound}},
		{"network", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}},
		{"no private home", noPrivateHome},
		{"spent limit", providers.WithFailure("opencode", providers.Quota, errors.New("free usage limit reached"))},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.gen.describe = func(context.Context, string, string) (string, error) { return "", c.err }
			a := e.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))
			b := e.image("1:C1", "1758000000.000200", "F2", noisePNG(t, 64, 64, 2))

			st := e.run()

			for _, id := range []int64{a, b} {
				r := e.row(id)
				assert.Equal(t, "pending", r.Status)
				assert.Zero(t, r.Attempts)
				assert.Empty(t, r.Error)
			}
			img, _ := e.gen.calls()
			assert.Equal(t, 1, img, "the run stops at the first unavailable call")
			assert.Zero(t, st.Failed)
			has, err := e.p.HasPending(context.Background())
			require.NoError(t, err)
			assert.True(t, has, "the rest is worked again next cycle")
		})
	}
}

// The item that failed as unavailable is deferred: it cannot head the
// queue and stop every run; the next run works the item behind it.
func TestPipeline_ModelUnavailableItemDeferred(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	failNext := true
	e.gen.describe = func(context.Context, string, string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if failNext {
			failNext = false
			return "", digest.WithCause(errors.New("API Error: 500"), digest.ErrAICall)
		}
		return `{"title":"T","description":"The image shows a thing.","text":"","keys":[]}`, nil
	}
	a := e.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))
	b := e.image("1:C1", "1758000000.000200", "F2", noisePNG(t, 64, 64, 2))

	e.run()
	assert.Equal(t, "pending", e.row(a).Status)
	assert.Zero(t, e.row(a).Attempts)
	assert.Equal(t, "pending", e.row(b).Status, "the run ended at A")

	e.run() // the clock is still before A's next_try_at
	assert.Equal(t, "ok", e.row(b).Status, "B is worked while A waits")
	assert.Equal(t, "pending", e.row(a).Status, "A is not retried before its time")
	img, _ := e.gen.calls()
	assert.Equal(t, 2, img)
}

func TestPipeline_BadReplyAndOwnTimeoutCountAttempts(t *testing.T) {
	e := newEnv(t)
	e.gen.describe = func(context.Context, string, string) (string, error) { return "not json", nil }
	bad := e.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))
	e.run()
	assert.Equal(t, 1, e.row(bad).Attempts)
	assert.Equal(t, "bad_output", e.row(bad).Error)

	// A CLI killed by the call's own deadline reports a transport-looking
	// error: it is the item's timeout.
	e2 := newEnv(t)
	prev := describeTimeout
	describeTimeout = 50 * time.Millisecond
	t.Cleanup(func() { describeTimeout = prev })
	e2.gen.describe = func(ctx context.Context, _, _ string) (string, error) {
		<-ctx.Done()
		return "", digest.WithCause(errors.New("signal: killed"), digest.ErrAICall)
	}
	slow := e2.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))
	synctest.Test(t, func(t *testing.T) { // the deadline passes in virtual time
		_, err := e2.p.Run(context.Background(), time.Minute)
		require.NoError(t, err)
	})
	assert.Equal(t, 1, e2.row(slow).Attempts)
	assert.Equal(t, "timeout", e2.row(slow).Error)
}
