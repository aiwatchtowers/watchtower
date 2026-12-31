package hub

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"watchtower/internal/chatstore"
	"watchtower/internal/hub/actions/handlers"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/slices/sources"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/wire"
	"watchtower/internal/policy"
)

// The AI chat from the phone, the hub's side (iPhone chat spec §4.5–§4.8,
// unified chat §6.4): an adapter over the daemon's chat engine — the chat_*
// handlers call it, the chat sources read it and its OnChange publishes
// them —, the requests the phone made, the relay-only capability and the
// timer that republishes what only time changes.

// chatKinds are the chat slice kinds: the Inbox Tune chat's tune_feed is
// dropped and republished with them (a grant change, a watch lapse).
var chatKinds = []hubslices.Kind{hubslices.KindChatList, hubslices.KindChatFeed, hubslices.KindChatPage, hubslices.KindChatSearch,
	hubslices.KindTuneFeed}

// grantKinds are the kinds a chat-grant change republishes: the chat kinds
// and the work alert, whose check-in alert carries the report's text only
// while every phone holds the grant. A watch-driven chat event leaves the
// alert alone (no visible change, and a pass writes the alert ledger).
var grantKinds = append(slices.Clone(chatKinds), hubslices.KindAskAlert)

// chatTickEvery is how often the chat timer looks at what time alone
// changes (a watch or request ending, a lease going stale, a grant or the
// capability changing in the sidecar): every slice it changes is
// republished within this.
const chatTickEvery = 5 * time.Second

// chatRequests is the handlers' ChatRequests over the sources' registers
// (the main chat's, the Tune sheet's: nil = no Tune): each request counts
// from when the phone asked (sources' lengths).
type chatRequests struct{ w, tune *sources.ChatWatches }

func (c chatRequests) WatchFeed(conv int64, purpose string, at time.Time) {
	watchFor(c.w, conv, purpose, at)
}

func (c chatRequests) WatchTune(conv int64, purpose string, at time.Time) {
	if c.tune != nil {
		watchFor(c.tune, conv, purpose, at)
	}
}

func watchFor(w *sources.ChatWatches, conv int64, purpose string, at time.Time) {
	length := sources.ChatOpenWatch
	if purpose == sources.ChatPurposePrefetch {
		length = sources.ChatPrefetchHold
	}
	w.Watch(conv, purpose, at.Add(length))
}

func (c chatRequests) RequestPage(conv, before int64, at time.Time) {
	c.w.Pages.Request(sources.ChatPageKey{Conversation: conv, Before: before}, at.Add(sources.ChatRequestHold))
}

func (c chatRequests) RequestSearch(query string, at time.Time) {
	c.w.Searches.Request(query, at.Add(sources.ChatRequestHold))
}

// chatFilesDir is <workspace>/chat_files: the folder beside the database
// file (ChatAttachmentStore.defaultRootDir); "" without a file.
func chatFilesDir(dbPath string) string {
	if dbPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(dbPath), chatstore.FilesDirName)
}

// onRelay says whether the hub runs on the hosted relay now: the switcher's
// active transport on a desktop host, the transport itself elsewhere.
func (h *hubRuntime) onRelay() bool {
	if h.sw != nil {
		return h.sw.IsActive(transport.KindRelay)
	}
	return h.tr != nil && h.tr.Kind() == transport.KindRelay
}

// chatAvailable is the chat capability (spec §4.8): on only on the relay
// and with the daemon's chat engine; the organization's workbench_only
// policy has no chat. A running Desktop app no longer matters: every turn,
// whoever starts it, runs on the one engine (unified chat §6.4).
func (h *hubRuntime) chatAvailable() (bool, string) {
	switch {
	case h.mode == policy.MobileWorkbenchOnly:
		return false, wire.ChatOffPolicy
	case h.wiring == nil || h.wiring.set == nil || h.wiring.set.ChatWatches == nil || h.wiring.chat == nil:
		return false, wire.ChatOffRunnerDown
	case !h.onRelay():
		return false, wire.ChatOffNotRelay
	}
	return true, ""
}

// inboxAvailable is the heartbeat's inbox capability (mobile Inbox spec
// §6): on while the hub publishes the Inbox (MobileSync allowed), else
// policy_off (POLICY-03: workbench_only, or any mode that keeps company data
// on the Mac); nil — no capability — on a hub without the daemon's tower.
func (h *hubRuntime) inboxAvailable() func() bool {
	if h.sup.o.Tower == nil {
		return nil
	}
	return func() bool { return h.mode == policy.MobileAllowed }
}

// chatDeps is the handlers' chat side (nil under workbench_only, where the
// sources have no chat).
func (h *hubRuntime) chatDeps(o Options, w *wiring, path string) *handlers.ChatDeps {
	if w.set.ChatWatches == nil {
		return nil
	}
	c := &handlers.ChatDeps{
		Available: h.chatAvailable,
		Requests:  chatRequests{w: w.set.ChatWatches, tune: w.set.TuneWatches},
		Tools:     o.ChatTools,
		FilesDir:  chatFilesDir(path),
		Spawn:     w.spawn,
	}
	if w.chat != nil {
		c.Engine = w.chat
	}
	if w.tune != nil {
		c.Tune = w.tune
	}
	return c
}

// chatTimer republishes the chat slices when something only time changes
// moved (no watchtower.db row changes for it, so the data_version watch
// never sees it): a feed watch, page or search ending; a lease going stale
// (an "answering" chat turning back to read); a phone's chat grant toggled
// in the sidecar; a watched Tune chat's turn lock taken or freed with no
// commit (a child killed with kill -9). And the heartbeat and tune_feed when
// the chat capability changed (the transport switching).
type chatTimer struct {
	watches *sources.ChatWatches
	// tune and held (nil = no Tune) are the Tune sheet's watches and a
	// conversation's turn lock probe.
	tune      *sources.ChatWatches
	held      func(conv int64) (bool, error)
	fresh     func(nowMS int64) ([]int64, error)
	grant     func() (string, error) // state.Store.ChatGrantState
	available func() (bool, string)
	now       func() time.Time
	publish   func(kinds ...hubslices.Kind)
	// grantMoved (nil = publish) takes the chat kinds when the grant moved
	// without a control op (the last chat phone removed): past a kind's
	// failure backoff, as OpAllow does.
	grantMoved func(kinds ...hubslices.Kind)
	// drain (nil = none) starts the waiting Watchman messages
	// (handlers.DrainTakenTurns): at the hub's start and on every tick.
	drain func(context.Context)

	primed                bool
	lastChat, lastCap     string
	lastLeases, lastGrant string
}

// check compares what time-only changes leave now with the last check and
// publishes what moved; the first check only records. A failed read is no
// change.
func (c *chatTimer) check() {
	now := c.now()
	pages := c.watches.Pages.Active(now)
	slices.SortFunc(pages, func(x, y sources.ChatPageKey) int {
		return cmp.Or(cmp.Compare(x.Conversation, y.Conversation), cmp.Compare(x.Before, y.Before))
	})
	searches := c.watches.Searches.Active(now)
	slices.Sort(searches)
	if fresh, err := c.fresh(now.UnixMilli()); err == nil {
		c.lastLeases = fmt.Sprint(fresh)
	}
	grant := c.lastGrant
	if g, err := c.grant(); err == nil {
		grant = g
	}
	chat := fmt.Sprintf("%v\x00%v\x00%q\x00%s\x00%s\x00%s", c.watches.ActiveFeeds(now), pages, searches, c.lastLeases, grant,
		c.tuneLocks(now))
	on, reason := c.available()
	capSig := fmt.Sprint(on, reason)
	if c.primed {
		switch {
		case grant != c.lastGrant && c.grantMoved != nil:
			c.grantMoved(grantKinds...)
		case chat != c.lastChat:
			c.publish(chatKinds...)
		}
		if capSig != c.lastCap {
			c.publish(hubslices.KindHeartbeat, hubslices.KindTuneFeed)
		}
	}
	c.primed, c.lastChat, c.lastCap, c.lastGrant = true, chat, capSig, grant
}

// tuneLocks is each watched Tune chat with its turn lock's state (a failed
// probe reads as free): the watch list and every lock change move it.
func (c *chatTimer) tuneLocks(now time.Time) string {
	if c.tune == nil || c.held == nil {
		return ""
	}
	convs := c.tune.ActiveFeeds(now)
	out := make([]string, len(convs))
	for i, conv := range convs {
		held, _ := c.held(conv)
		out[i] = fmt.Sprintf("%d:%t", conv, held)
	}
	return fmt.Sprint(out)
}

// run checks every chatTickEvery until ctx ends.
func (c *chatTimer) run(ctx context.Context) {
	t := time.NewTicker(chatTickEvery)
	defer t.Stop()
	tick := func() {
		c.check()
		if c.drain != nil {
			c.drain(ctx)
		}
	}
	tick()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}
