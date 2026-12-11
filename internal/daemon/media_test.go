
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
