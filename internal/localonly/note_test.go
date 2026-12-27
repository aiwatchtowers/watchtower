package localonly

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"testing"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/providerrouting"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAsWait(t *testing.T) {
	wait := &Waiting{Reason: ServerDown}
	assert.Same(t, wait, AsWait(fmt.Errorf("digest pipeline: %w", errors.Join(wait, wait))))
	assert.Nil(t, AsWait(errors.Join(wait, errors.New("boom"))), "the other failure must show")
	assert.Nil(t, AsWait(&ItemError{Kind: BadReply}))
	assert.Nil(t, AsWait(nil))
}

func TestNoteCall(t *testing.T) {
	const tag = "tracks.extract_batch"
	wait := fmt.Errorf("batch AI generation failed: %w", &Waiting{Reason: ServerDown})
	item := fmt.Errorf("batch AI generation failed: %w", &ItemError{Kind: BadReply})
	quota := fmt.Errorf("batch AI generation failed: %w", &providerrouting.Deferred{Provider: "claude"})
	background := aiconsent.WithAdmitted(context.Background(), "phase:test")
	owner := aiconsent.WithOwnerStarted(context.Background())
	ended, cancel := context.WithCancel(background)
	cancel()

	for name, tc := range map[string]struct {
		ctx     context.Context
		before  bool
		err     error
		waiting bool
	}{
		"a background wait writes the row":            {background, false, wait, true},
		"also after the caller's context ended":       {ended, false, wait, true},
		"an owner's action writes none":               {owner, false, wait, false},
		"an owner's request the daemon runs does":     {WithBackgroundWait(owner), false, wait, true},
		"a success clears it":                         {background, true, nil, false},
		"a success after the caller's context ended":  {ended, true, nil, false},
		"a failure at one item clears it":             {background, true, item, false},
		"an owner's success clears it":                {owner, true, nil, false},
		"a run with one wait keeps it":                {background, true, errors.Join(item, wait), true},
		"an ordinary error leaves it":                 {background, true, errors.New("boom"), true},
		"an ordinary error writes none":               {background, false, errors.New("boom"), false},
		"an owner's wait leaves the background one's": {owner, true, wait, true},
		"a provider without quota writes none":        {background, false, quota, false},
		"a provider without quota leaves it":          {background, true, quota, true},
		"a success with nothing waiting":              {background, false, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			d, err := db.Open(":memory:")
			require.NoError(t, err)
			t.Cleanup(func() { d.Close() })
			logger := log.New(io.Discard, "", 0)
			if tc.before {
				NoteCall(background, d, logger.Printf, tag, wait)
			}
			NoteCall(tc.ctx, d, logger.Printf, tag, tc.err)
			waiting, err := d.LocalWaitingByTag()
			require.NoError(t, err)
			assert.Equal(t, tc.waiting, len(waiting) > 0)
		})
	}
}

// The row keeps the code of the last wait's reason.
func TestNoteCall_KeepsTheLastReason(t *testing.T) {
	d, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { d.Close() })
	background := aiconsent.WithAdmitted(context.Background(), "phase:test")
	for _, reason := range []Reason{ServerDown, ModelNotLoaded, Busy} {
		NoteCall(background, d, t.Logf, "digest.channel", fmt.Errorf("digest: %w", &Waiting{Reason: reason, Cause: errors.New("detail")}))
		waiting, err := d.LocalWaitingByTag()
		require.NoError(t, err)
		assert.Equal(t, string(reason), waiting["digest.channel"].Reason)
	}
}

// The model came back and the only item failed there three times: nothing waits
// for the model any more.
func TestNoteCall_AnItemFailingThreeTimesIsNotWaiting(t *testing.T) {
	d, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { d.Close() })
	ctx := aiconsent.WithAdmitted(context.Background(), "phase:test")
	item := &ItemError{Kind: BadReply}
	for _, err := range []error{&Waiting{Reason: ServerDown}, item, item, item} {
		NoteCall(ctx, d, t.Logf, "memory.extract", err)
	}
	waiting, err := d.LocalWaitingByTag()
	require.NoError(t, err)
	assert.Empty(t, waiting)
}
