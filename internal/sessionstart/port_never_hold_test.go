package sessionstart

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
)

// PROJ-12: the host learns which line's Return it must never hold.
func TestPortDeliverPassesNeverHold(t *testing.T) {
	d := testDeps()
	d.DB = db.OpenTestDB(t)
	h := newDeliverHost(d.scope())
	p := hostPort(h, d)
	defer func() { _ = p.Close() }()
	for _, never := range []bool{true, false} {
		_, err := p.Deliver(context.Background(), handlers.DeliverRequest{SessionID: 1, Run: 1, Text: "line", NeverHold: never})
		require.NoError(t, err)
		<-h.read
	}
	reqs, _ := h.seen()
	require.Len(t, reqs, 2)
	assert.True(t, reqs[0].NeverHold)
	assert.False(t, reqs[1].NeverHold)
}
