package sessionstart

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
)

// deliverHost is an in-memory host for Port.Deliver (#3436): it lists rows
// 1 and 2 in the port's scope and answers each Deliver submitted, a row in
// block only once release is closed. It counts the connections dialled and
// keeps every request it read.
type deliverHost struct {
	scope   string
	block   map[int64]bool
	release chan struct{}

	mu       sync.Mutex
	dials    int
	requests []sessionhost.DeliverReq
	// read is told each request as it is read.
	read chan sessionhost.DeliverReq
}

func newDeliverHost(scope string) *deliverHost {
	return &deliverHost{scope: scope, block: map[int64]bool{}, release: make(chan struct{}),
		read: make(chan sessionhost.DeliverReq, 8)}
}

func (h *deliverHost) dialer() func(context.Context) (*sessionhost.Client, error) {
	return func(ctx context.Context) (*sessionhost.Client, error) {
		h.mu.Lock()
		h.dials++
		h.mu.Unlock()
		client, host := net.Pipe()
		go h.serve(host)
		return sessionhost.NewClient(ctx, client)
	}
}

func (h *deliverHost) serve(nc net.Conn) {
	defer func() { _ = nc.Close() }()
	reply := func(t sessionhost.FrameType, v any) bool {
		p, _ := json.Marshal(v)
		return sessionhost.WriteFrame(nc, t, p) == nil
	}
	if _, _, err := sessionhost.ReadFrame(nc); err != nil {
		return
	}
	if !reply(sessionhost.HelloOK, sessionhost.HelloMsg{Version: sessionhost.ProtocolVersion, Pid: 1,
		Features: []string{sessionhost.FeatureNativeLine}}) {
		return
	}
	for {
		t, p, err := sessionhost.ReadFrame(nc)
		if err != nil {
			return
		}
		switch t {
		case sessionhost.List:
			rows := []sessionhost.SessionInfo{
				{Row: 1, Run: "r1", Launch: 1, Scope: h.scope},
				{Row: 2, Run: "r2", Launch: 1, Scope: h.scope},
			}
			if !reply(sessionhost.Listed, sessionhost.ListResp{Sessions: rows}) {
				return
			}
		case sessionhost.Deliver:
			var r sessionhost.DeliverReq
			_ = json.Unmarshal(p, &r)
			h.mu.Lock()
			h.requests = append(h.requests, r)
			h.mu.Unlock()
			h.read <- r
			if h.block[r.Row] {
				<-h.release
			}
			if !reply(sessionhost.Delivered, sessionhost.DeliveredMsg{ID: r.ID, Outcome: handlers.DeliverSubmitted}) {
				return
			}
		default: // the port sends nothing else on these calls
		}
	}
}

func (h *deliverHost) seen() ([]sessionhost.DeliverReq, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]sessionhost.DeliverReq(nil), h.requests...), h.dials
}

// hostPort is a port whose connections all reach h.
func hostPort(h *deliverHost, d Deps) *Port {
	p := newPort(d, nil)
	p.control.dial = h.dialer()
	p.deliver.dial = h.dialer()
	return p
}

func testDeps() Deps { return Deps{Socket: "unused.sock", DBPath: "/tmp/acme/watchtower.db"} }

type delivered struct {
	res handlers.DeliverResult
	err error
}

func deliverAsync(p *Port, row int64) chan delivered {
	out := make(chan delivered, 1)
	go func() {
		res, err := p.Deliver(context.Background(), handlers.DeliverRequest{SessionID: row, Run: 1, Text: "line"})
		out <- delivered{res, err}
	}()
	return out
}

// P23: a delivery the host holds never holds up a delivery into another
// session: each Deliver has its own connection, so two hub deliveries run
// side by side and the second ends first.
func TestPortDeliversInParallel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testDeps()
		h := newDeliverHost(d.scope())
		h.block[1] = true
		p := hostPort(h, d)
		defer func() { _ = p.Close() }()

		slow := deliverAsync(p, 1)
		assert.Equal(t, int64(1), (<-h.read).Row)
		fast := deliverAsync(p, 2)
		assert.Equal(t, int64(2), (<-h.read).Row)
		got := <-fast
		require.NoError(t, got.err)
		assert.Equal(t, handlers.DeliverSubmitted, got.res.Outcome)
		synctest.Wait()
		select {
		case <-slow:
			t.Fatal("the held delivery ended before the host answered it")
		default:
		}
		close(h.release)
		got = <-slow
		require.NoError(t, got.err)
		assert.Equal(t, handlers.DeliverSubmitted, got.res.Outcome)
		_, dials := h.seen()
		// One control connection for the lists, one for each delivery.
		assert.Equal(t, 3, dials)
	})
}

// Close ends a delivery in flight (its call fails, the request having gone
// to the host, so it is not "not sent"); a delivery after Close is refused
// before anything is written.
func TestPortCloseEndsOpenDeliveries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testDeps()
		h := newDeliverHost(d.scope())
		h.block[1] = true
		p := hostPort(h, d)
		defer close(h.release)

		open := deliverAsync(p, 1)
		<-h.read
		require.NoError(t, p.Close())
		got := <-open
		require.Error(t, got.err)
		assert.NotErrorIs(t, got.err, askanswer.ErrDeliverNotSent, "the request reached the host")

		_, err := p.Deliver(context.Background(), handlers.DeliverRequest{SessionID: 2, Run: 1, Text: "after"})
		assert.ErrorIs(t, err, askanswer.ErrDeliverNotSent)
		reqs, _ := h.seen()
		assert.Len(t, reqs, 1, "nothing was written after Close")
	})
}

// A delivery whose connection cannot be dialled wrote nothing: its error
// is ErrDeliverNotSent, so the caller may send the line again.
func TestPortDeliverDialFailureIsNotSent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testDeps()
		h := newDeliverHost(d.scope())
		p := hostPort(h, d)
		defer func() { _ = p.Close() }()
		p.deliver.dial = func(context.Context) (*sessionhost.Client, error) {
			return nil, errors.New("no host")
		}
		_, err := p.Deliver(context.Background(), handlers.DeliverRequest{SessionID: 2, Run: 1, Text: "line"})
		assert.ErrorIs(t, err, askanswer.ErrDeliverNotSent)
		reqs, _ := h.seen()
		assert.Empty(t, reqs)
	})
}

// R9: a native-eligible request carries the conversation id the session's
// row holds; a row with none, and a request not native, send none.
func TestPortDeliverPassesTheConversation(t *testing.T) {
	database := db.OpenTestDB(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	const conv = "0b6c1f7e-3c2a-4d5e-9f10-2a3b4c5d6e7f"
	_, err = database.Exec(`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, claude_session_id)
		VALUES (1, ?, 'claude', 's', '/tmp/acme', ?)`, wb, conv)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path)
		VALUES (2, ?, 'codex', 's', '/tmp/acme')`, wb)
	require.NoError(t, err)

	d := testDeps()
	d.DB = database
	h := newDeliverHost(d.scope())
	p := hostPort(h, d)
	defer func() { _ = p.Close() }()
	for _, r := range []handlers.DeliverRequest{
		{SessionID: 1, Run: 1, Text: "native", AllowNative: true},
		{SessionID: 1, Run: 1, Text: "paste"},
		{SessionID: 2, Run: 1, Text: "no id", AllowNative: true},
	} {
		_, err := p.Deliver(context.Background(), r)
		require.NoError(t, err)
		<-h.read
	}
	reqs, _ := h.seen()
	require.Len(t, reqs, 3)
	assert.True(t, reqs[0].AllowNative)
	assert.Equal(t, conv, reqs[0].Conversation)
	assert.False(t, reqs[1].AllowNative)
	assert.Empty(t, reqs[1].Conversation)
	assert.True(t, reqs[2].AllowNative)
	assert.Empty(t, reqs[2].Conversation, "no id recorded: the host pastes")
}

// A delivery cancelled after its connection is dialled but before the
// request is written wrote nothing: ErrDeliverNotSent, so the line goes back
// to the queue instead of failing as maybe-delivered.
func TestPortDeliverCancelBeforeTheWriteIsNotSent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testDeps()
		h := newDeliverHost(d.scope())
		p := hostPort(h, d)
		defer func() { _ = p.Close() }()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		dial := h.dialer()
		p.deliver.dial = func(dctx context.Context) (*sessionhost.Client, error) {
			c, err := dial(dctx)
			cancel()
			return c, err
		}
		_, err := p.Deliver(ctx, handlers.DeliverRequest{SessionID: 2, Run: 1, Text: "line"})
		require.Error(t, err)
		assert.ErrorIs(t, err, askanswer.ErrDeliverNotSent)
		reqs, _ := h.seen()
		assert.Empty(t, reqs)
	})
}
