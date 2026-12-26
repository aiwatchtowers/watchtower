package journal

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every record's header carries the writer's format and binary version
// (spec §5, plan Task 16), and Pull hands them on with the batch.
func TestAOHBatchHeaderCarriesFormatAndVersion(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f, saver := memZone(t, now)
	p := journalDB(t)
	w := testWriter(p)
	w.Version = "v9.9.9-test"
	ctx := context.Background()
	mustExec(t, p, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'https://example.com/1.png')`)
	shipAll(t, w, saver, pack(t, w, 1))

	got, err := Pull(ctx, f, saver.Zone, singleKey{testKey}, aohHost, 0, nil)
	require.NoError(t, err)
	require.Len(t, got.Batches, 1)
	assert.Equal(t, Format, got.Batches[0].Format)
	assert.Equal(t, "v9.9.9-test", got.Batches[0].Version)
}
