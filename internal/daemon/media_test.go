package daemon

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/llmusage"
	"watchtower/internal/media"
)

// mediaTestGen is a vision-capable generator; every call fails when fail.
type mediaTestGen struct {
	fail  bool
	calls atomic.Int32
}

func (g *mediaTestGen) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	g.calls.Add(1)
	if g.fail {
		return "", nil, "", errors.New("provider down")
	}
	return `{"title":"Page","summary":"The page describes something."}`, nil, "", nil
}

func (g *mediaTestGen) GenerateWithImage(context.Context, string, string, string, string) (string, *digest.Usage, error) {
	g.calls.Add(1)
	if g.fail {
		return "", nil, errors.New("provider down")
	}
	return `{"title":"Chart","description":"The image shows a chart.","text":"","keys":[]}`, &digest.Usage{Tokens: llmusage.Tokens{Input: 4, Output: 2}}, nil
}

// mediaTestOpener serves one noise PNG for every item and records the
// locators it was handed.
type mediaTestOpener struct {
	opens    atomic.Int32
	mu       sync.Mutex
	locators []string
}

func (o *mediaTestOpener) opened() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.locators...)
}

func (o *mediaTestOpener) Open(_ context.Context, it db.MediaItem, _ int64) (io.ReadCloser, string, error) {
	o.opens.Add(1)
	o.mu.Lock()
	o.locators = append(o.locators, it.Locator)
	o.mu.Unlock()
	rng := rand.New(rand.NewSource(1))
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for i := range img.Pix {
		img.Pix[i] = byte(rng.Intn(256))
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return nil, "", err
	}
	return io.NopCloser(&b), "image/png", nil
}

// mediaTestParent is the Slack message every seeded media row hangs on.
var mediaTestParent = db.MediaParent{Kind: "slack", SlackChannelID: "1:CM", SlackTS: "1758000000.000100"}

// seedMediaParent opens media recording and inserts the Slack message the
// rows hang on.
func seedMediaParent(t *testing.T, database *db.DB) {
	t.Helper()
	require.NoError(t, database.SetMediaStartAt(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)))
	_, err := database.Exec(`INSERT INTO channels (id, name, type) VALUES ('1:CM', 'media', 'public')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:CM', '1758000000.000100', '1:U1', 'look')`)
	require.NoError(t, err)
}

// seedPendingMedia records one pending Slack-file image and returns its id.
func seedPendingMedia(t *testing.T, database *db.DB) (imageID int64) {
	t.Helper()
	seedMediaParent(t, database)
	p := mediaTestParent
	p.ContentAt = time.Now()
	_, err := db.RecordMedia(context.Background(), database, p, []db.MediaFound{
		{Kind: "image", Locator: "F1", MediaType: "image/png"},
	})
	require.NoError(t, err)
	require.NoError(t, database.QueryRow(`SELECT id FROM media_items WHERE kind = 'image'`).Scan(&imageID))
	return imageID
}

// insertStrayLinkMedia inserts by direct SQL, as an older binary would have
// recorded them (RecordMedia refuses both), a pending link row and a pending
// external "url:" image row on the seeded message, and returns their ids.
func insertStrayLinkMedia(t *testing.T, database *db.DB) (linkID, urlImageID int64) {
	t.Helper()
	p := mediaTestParent
	insert := func(kind, u string) int64 {
		res, err := database.Exec(`INSERT INTO media_items (slack_channel_id, slack_ts, parent_kind, parent_key, scope,
				content_at, kind, locator, fetch_url, content_key, status)
			VALUES (?, ?, 'slack', ?, ?, ?, ?, ?, ?, ?, 'pending')`,
			p.SlackChannelID, p.SlackTS, p.Key(), p.Scope(), time.Now().UTC().Format(time.RFC3339),
			kind, "url:"+u, u, "url:"+u)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	return insert("link", "https://example.com/a"), insert("image", "https://example.com/pic.png")
}

func mediaRowExists(t *testing.T, database *db.DB, id int64) bool {
	t.Helper()
	var n int
	require.NoError(t, database.QueryRow(`SELECT count(*) FROM media_items WHERE id = ?`, id).Scan(&n))
	return n > 0
}

func pipelineRunErrors(t *testing.T, database *db.DB, pipeline string) []string {
	t.Helper()
	rows, err := database.Query(`SELECT COALESCE(error_msg, '') FROM pipeline_runs WHERE pipeline = ? ORDER BY id`, pipeline)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

func newMediaTestPipeline(d *Daemon, database *db.DB, gen digest.Generator, op media.Opener) {
	d.SetMediaPipeline(&media.Pipeline{
		DB: database, Gen: gen, WorkspaceDir: d.config.WorkspaceDir(),
		Openers: map[string]media.Opener{"slack": op}, Logger: d.logger,
	})
}

// assertMediaUntouched: the rows were never worked (no fetch, no open).
func assertMediaUntouched(t *testing.T, database *db.DB, ids ...int64) {
	t.Helper()
	for _, id := range ids {
		var status, describedAt string
		var attempts int
		require.NoError(t, database.QueryRow(`SELECT status, attempts, described_at FROM media_items WHERE id = ?`, id).
			Scan(&status, &attempts, &describedAt))
		assert.Equal(t, "pending", status)
		assert.Zero(t, attempts)
		assert.Empty(t, describedAt)
	}
}

func TestPhaseMediaDescribe_KnowledgeOffWritesNothing(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = false
	img := seedPendingMedia(t, database)
	link, urlImg := insertStrayLinkMedia(t, database)
	gen, op := &mediaTestGen{}, &mediaTestOpener{}
	newMediaTestPipeline(d, database, gen, op)

	d.phaseMediaDescribe(context.Background())

	assert.Zero(t, gen.calls.Load(), "no model call")
	assert.Zero(t, op.opens.Load(), "no download")
	assertMediaUntouched(t, database, img)
	assert.True(t, mediaRowExists(t, database, link), "Knowledge off: no sweep")
	assert.True(t, mediaRowExists(t, database, urlImg), "Knowledge off: no sweep")
	assert.Zero(t, countPipelineRuns(t, database, "media-describe"))
}

func TestPhaseMediaDescribe_NoPlanGate(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	img := seedPendingMedia(t, database)
	gen, op := &mediaTestGen{}, &mediaTestOpener{}
	newMediaTestPipeline(d, database, gen, op)
	require.NoError(t, database.UpsertPlanUsageStatus(db.PlanUsageStatus{State: "ok", UpdatedAt: time.Now(),
		LimitsJSON: `[{"key":"session","group":"x","percent":90,"projection":{"state":"will_hit"}}]`}))

	d.phaseMediaDescribe(context.Background())
	assert.Equal(t, 1, countPipelineRuns(t, database, "media-describe"))
	var status string
	require.NoError(t, database.QueryRow(`SELECT status FROM media_items WHERE id = ?`, img).Scan(&status))
	assert.Equal(t, "ok", status, "a projected plan limit does not hold the image back")
}

func TestPhaseMediaDescribe_ErrorDoesNotStopKnowledgeIndex(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	img := seedPendingMedia(t, database)
	gen := &mediaTestGen{fail: true}
	newMediaTestPipeline(d, database, gen, &mediaTestOpener{})

	d.runSync(context.Background(), context.Background())

	assert.Positive(t, gen.calls.Load(), "the failing generator was called")
	var attempts int
	require.NoError(t, database.QueryRow(`SELECT attempts FROM media_items WHERE id = ?`, img).Scan(&attempts))
	assert.Equal(t, 1, attempts)
	assert.Equal(t, 1, countPipelineRuns(t, database, "media-describe"))
	assert.Equal(t, 1, countPipelineRuns(t, database, "knowledge-index"), "the index still runs this cycle")
	var errMsg string
	require.NoError(t, database.QueryRow(`SELECT COALESCE(error_msg, '') FROM pipeline_runs WHERE pipeline = 'media-describe'`).Scan(&errMsg))
	assert.Empty(t, errMsg, "media errors are logged only")
}

func TestPhaseMediaDescribe_IdleCycleWritesNoRun(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	gen := &mediaTestGen{}
	newMediaTestPipeline(d, database, gen, &mediaTestOpener{})

	d.phaseMediaDescribe(context.Background())

	assert.Zero(t, countPipelineRuns(t, database, "media-describe"), "nothing pending: no run row")
	assert.Zero(t, gen.calls.Load())
}

// An idle cycle (no image to describe) still sweeps the link rows and
// external "url:" image rows an older binary left: both are deleted, none
// is opened, and the clean idle cycle writes no pipeline_runs row.
func TestPhaseMediaDescribe_IdleCycleSweepsLinkRows(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	seedMediaParent(t, database)
	link, urlImg := insertStrayLinkMedia(t, database)
	gen, op := &mediaTestGen{}, &mediaTestOpener{}
	newMediaTestPipeline(d, database, gen, op)

	d.phaseMediaDescribe(context.Background())

	assert.False(t, mediaRowExists(t, database, link), "the link row is swept")
	assert.False(t, mediaRowExists(t, database, urlImg), "the url: image row is swept")
	assert.Zero(t, op.opens.Load(), "nothing is opened")
	assert.Zero(t, gen.calls.Load())
	assert.Zero(t, countPipelineRuns(t, database, "media-describe"), "a clean idle cycle writes no run row")
}

// With images to describe, the cycle sweeps the stray link rows first and
// describes the file images; no link row reaches an opener.
func TestPhaseMediaDescribe_SweepsLinksAndDescribesImages(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	img := seedPendingMedia(t, database)
	link, urlImg := insertStrayLinkMedia(t, database)
	gen, op := &mediaTestGen{}, &mediaTestOpener{}
	newMediaTestPipeline(d, database, gen, op)

	d.phaseMediaDescribe(context.Background())

	assert.False(t, mediaRowExists(t, database, link))
	assert.False(t, mediaRowExists(t, database, urlImg))
	assert.Equal(t, []string{"F1"}, op.opened(), "only the file image is opened")
	var status string
	require.NoError(t, database.QueryRow(`SELECT status FROM media_items WHERE id = ?`, img).Scan(&status))
	assert.Equal(t, "ok", status)
	assert.Equal(t, []string{""}, pipelineRunErrors(t, database, "media-describe"))
}

// A sweep that fails is not an idle cycle: it is logged and one
// media-describe run row carries the error, even with nothing to describe.
func TestPhaseMediaDescribe_SweepErrorOnIdleCycleWritesRun(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	gen, op := &mediaTestGen{}, &mediaTestOpener{}
	newMediaTestPipeline(d, database, gen, op)
	d.sweepLinkMedia = func(context.Context) (int64, error) { return 0, errors.New("sweep broke") }

	d.phaseMediaDescribe(context.Background())

	runs := pipelineRunErrors(t, database, "media-describe")
	require.Len(t, runs, 1)
	assert.Contains(t, runs[0], "sweep broke")
	assert.Zero(t, op.opens.Load())
	assert.Zero(t, gen.calls.Load())
}

// With pending images a failing sweep is carried on the cycle's run row and
// the images are still described.
func TestPhaseMediaDescribe_SweepErrorWithPendingStillDescribes(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	img := seedPendingMedia(t, database)
	gen, op := &mediaTestGen{}, &mediaTestOpener{}
	newMediaTestPipeline(d, database, gen, op)
	d.sweepLinkMedia = func(context.Context) (int64, error) { return 0, errors.New("sweep broke") }

	d.phaseMediaDescribe(context.Background())

	runs := pipelineRunErrors(t, database, "media-describe")
	require.Len(t, runs, 1)
	assert.Contains(t, runs[0], "sweep broke")
	var status string
	require.NoError(t, database.QueryRow(`SELECT status FROM media_items WHERE id = ?`, img).Scan(&status))
	assert.Equal(t, "ok", status, "the describe work goes on")
	assert.Equal(t, []string{"F1"}, op.opened())
}

// offOpener answers every item with its source off: the row only waits.
type offOpener struct{ opens atomic.Int32 }

func (o *offOpener) Open(context.Context, db.MediaItem, int64) (io.ReadCloser, string, error) {
	o.opens.Add(1)
	return nil, "", media.ErrSourceOff
}

func TestPhaseMediaDescribe_OnlyWaitingRowsIsIdle(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	img := seedPendingMedia(t, database)
	op := &offOpener{}
	newMediaTestPipeline(d, database, &mediaTestGen{}, op)

	d.phaseMediaDescribe(context.Background())
	require.Equal(t, 1, countPipelineRuns(t, database, "media-describe"), "the first cycle works the rows")
	d.phaseMediaDescribe(context.Background())

	assert.Equal(t, 1, countPipelineRuns(t, database, "media-describe"), "a cycle with only waiting rows writes no run row")
	assert.Equal(t, int32(1), op.opens.Load(), "the waiting row is not opened again")
	var status string
	var attempts int
	require.NoError(t, database.QueryRow(`SELECT status, attempts FROM media_items WHERE id = ?`, img).Scan(&status, &attempts))
	assert.Equal(t, "pending", status)
	assert.Zero(t, attempts)
}

// A clean sweep and a Run that fails (here the temp dir cannot be made):
// the cycle's run row carries the run's error, not a success.
func TestPhaseMediaDescribe_RunErrorReachesRunRow(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	seedPendingMedia(t, database)
	notDir := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(notDir, []byte("x"), 0o600))
	d.SetMediaPipeline(&media.Pipeline{DB: database, Gen: &mediaTestGen{}, WorkspaceDir: notDir,
		Openers: map[string]media.Opener{"slack": &mediaTestOpener{}}, Logger: d.logger})

	d.phaseMediaDescribe(context.Background())

	runs := pipelineRunErrors(t, database, "media-describe")
	require.Len(t, runs, 1)
	assert.Contains(t, runs[0], "temp dir")
}

// A clean sweep and a HasPending that fails: the idle branch writes one run
// row carrying that error (a failed check is not an idle cycle).
func TestPhaseMediaDescribe_HasPendingErrorReachesRunRow(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	newMediaTestPipeline(d, database, &mediaTestGen{}, &mediaTestOpener{})
	d.sweepLinkMedia = func(context.Context) (int64, error) { return 0, nil }
	_, err := database.Exec(`ALTER TABLE media_state RENAME TO media_state_gone`)
	require.NoError(t, err)

	d.phaseMediaDescribe(context.Background())

	runs := pipelineRunErrors(t, database, "media-describe")
	require.Len(t, runs, 1)
	assert.Contains(t, runs[0], "media_state")
}

// A shutdown that cancels the cycle during the sweep ends the phase: no
// HasPending on the cancelled context, no "context canceled" log line and
// no run row.
func TestPhaseMediaDescribe_CancelDuringSweepEndsQuietly(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	var logBuf bytes.Buffer
	d.SetLogger(log.New(&logBuf, "", 0))
	seedPendingMedia(t, database)
	op := &mediaTestOpener{}
	newMediaTestPipeline(d, database, &mediaTestGen{}, op)
	ctx, cancel := context.WithCancel(context.Background())
	d.sweepLinkMedia = func(context.Context) (int64, error) { cancel(); return 0, context.Canceled }

	d.phaseMediaDescribe(ctx)

	assert.Empty(t, logBuf.String())
	assert.Zero(t, countPipelineRuns(t, database, "media-describe"))
	assert.Zero(t, op.opens.Load())
}

// cancelOnCheckGen cancels the cycle when HasPending asks for its image
// capability, so the pending check runs on a cancelled context.
type cancelOnCheckGen struct {
	mediaTestGen
	cancel context.CancelFunc
}

func (g *cancelOnCheckGen) ImageCapability() bool { g.cancel(); return true }

// A shutdown that cancels the cycle during HasPending is not a failure: no
// log line and no media-describe run row.
func TestPhaseMediaDescribe_CancelDuringHasPendingEndsQuietly(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	var logBuf bytes.Buffer
	d.SetLogger(log.New(&logBuf, "", 0))
	seedPendingMedia(t, database)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	op := &mediaTestOpener{}
	newMediaTestPipeline(d, database, &cancelOnCheckGen{cancel: cancel}, op)
	d.sweepLinkMedia = func(context.Context) (int64, error) { return 0, nil }

	d.phaseMediaDescribe(ctx)

	assert.Empty(t, logBuf.String())
	assert.Zero(t, countPipelineRuns(t, database, "media-describe"))
	assert.Zero(t, op.opens.Load())
}

// A sweep that failed for real while the cycle was live keeps its run row
// when a shutdown then lands during HasPending: the row carries the sweep's
// error only, never the shutdown's, and no describe run starts.
func TestPhaseMediaDescribe_SweepErrorThenCancelDuringHasPendingWritesRun(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	seedPendingMedia(t, database)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	op := &mediaTestOpener{}
	newMediaTestPipeline(d, database, &cancelOnCheckGen{cancel: cancel}, op)
	d.sweepLinkMedia = func(context.Context) (int64, error) { return 0, errors.New("sweep broke") }

	d.phaseMediaDescribe(ctx)

	runs := pipelineRunErrors(t, database, "media-describe")
	require.Len(t, runs, 1)
	assert.Contains(t, runs[0], "sweep broke")
	assert.NotContains(t, runs[0], "context canceled")
	assert.Zero(t, op.opens.Load(), "no describe run after the shutdown")
}

// A sweep that failed for real keeps its run row when a shutdown lands
// right after it, before HasPending: the row carries the sweep's error only.
func TestPhaseMediaDescribe_SweepErrorThenCancelBeforeHasPendingWritesRun(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	seedPendingMedia(t, database)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	op := &mediaTestOpener{}
	newMediaTestPipeline(d, database, &mediaTestGen{}, op)
	d.sweepLinkMedia = func(context.Context) (int64, error) { cancel(); return 0, errors.New("sweep broke") }

	d.phaseMediaDescribe(ctx)

	runs := pipelineRunErrors(t, database, "media-describe")
	require.Len(t, runs, 1)
	assert.Contains(t, runs[0], "sweep broke")
	assert.NotContains(t, runs[0], "context canceled")
	assert.Zero(t, op.opens.Load(), "no describe run after the shutdown")
}

// cancelOnOpenOpener cancels the cycle when it is handed an item, the way a
// daemon stop lands while a describe run is working.
type cancelOnOpenOpener struct {
	mediaTestOpener
	cancel context.CancelFunc
}

func (o *cancelOnOpenOpener) Open(ctx context.Context, it db.MediaItem, maxBytes int64) (io.ReadCloser, string, error) {
	o.cancel()
	return o.mediaTestOpener.Open(ctx, it, maxBytes)
}

// A shutdown during Run is not a failure: the cycle's run row carries no
// error and nothing is logged as a media error.
func TestPhaseMediaDescribe_CancelDuringRunLeavesNoError(t *testing.T) {
	d, database := newKnowledgeTestDaemon(t)
	d.config.Knowledge.Enabled = true
	var logBuf bytes.Buffer
	d.SetLogger(log.New(&logBuf, "", 0))
	seedPendingMedia(t, database)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	op := &cancelOnOpenOpener{cancel: cancel}
	newMediaTestPipeline(d, database, &mediaTestGen{}, op)
	d.sweepLinkMedia = func(context.Context) (int64, error) { return 0, nil }

	d.phaseMediaDescribe(ctx)

	require.Equal(t, int32(1), op.opens.Load(), "the run started")
	assert.Equal(t, []string{""}, pipelineRunErrors(t, database, "media-describe"))
	assert.NotContains(t, logBuf.String(), "context canceled")
}
