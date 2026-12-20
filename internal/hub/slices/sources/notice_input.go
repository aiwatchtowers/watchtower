package sources

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"watchtower/internal/hub/alerts"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
	notifyrules "watchtower/internal/notify"
)

// EventNotice is the work alert event of a notice: a notification the Mac
// detected and put in the notification_events outbox (meeting transcript,
// briefing, automation run, …). Its record is ask_alert-ntc-<key>.
const EventNotice = "notice"

// noticePage is how many outbox rows one read takes; a pass reads page
// after page until the outbox is drained.
const noticePage = 200

// noticeKey is the ledger key and record id of the outbox row key.
func noticeKey(key string) string { return "ntc-" + key }

// noticeItems is the notice input of the ask_alert source. It first decides
// every outbox row after the watermark (hub meta notice_watermark), once, at
// its first sight: a kind the catalog does not know or that cannot reach
// the phone is skipped, as is a non-agents kind under MobileSync
// workbench_only; a row older than the push freshness (alerts.Freshness, a
// hub that was down), one the owner's rules refuse for the phone (c.Notify,
// read as a snapshot) and one met while the owner is at the Mac (away is
// false; it is always true under phone mode always) is seen and never
// pushed; the rest is pushed. The ledger notes each page's keys before the
// watermark moves past the page; a key the ledger already holds (a crash
// between the two, an overlapping pass) is never decided again.
//
// It then returns one item per outbox row within WorkAlertLifetime whose
// ntc-<key> mark was pushed in the current generation within that lifetime.
// Every item is in the ledger with seen_at equal to its push, so the
// source's prune (seen over WorkAlertLifetime ago) never drops one.
func noticeItems(ctx context.Context, c WorkAlertConfig, workbenchOnly bool, away bool, stamp time.Time) ([]slices.Item, error) {
	_, known, err := c.Store.WorkAlertMarks(ctx)
	if err != nil {
		return nil, err
	}
	if err := decideNotices(ctx, c, known, workbenchOnly, away, stamp); err != nil {
		return nil, err
	}
	gen, marks, err := c.Store.WorkAlertMarks(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := notifyrules.EventsAfter(ctx, c.DB, stamp.Add(-WorkAlertLifetime), "", 0)
	if err != nil {
		return nil, err
	}
	var out []slices.Item
	for _, e := range rows {
		key := noticeKey(e.Key)
		m, ok := marks[key]
		if !ok || !m.Pushed() || m.Generation != gen || stamp.Sub(m.PushedAt) > WorkAlertLifetime {
			continue
		}
		k, ok := notifyrules.Lookup(e.KindID)
		if !ok {
			continue
		}
		b, err := wire.Marshal(noticePayload(e, k, key))
		if err != nil {
			return nil, fmt.Errorf("encoding a notice: %w", err)
		}
		out = append(out, slices.Item{ID: key, Payload: b})
	}
	return out, nil
}

// decideNotices reads the outbox after the watermark, page by page, notes
// each page's keys not in known (pushing the ones that push) and moves the
// watermark to the page's last row.
func decideNotices(ctx context.Context, c WorkAlertConfig, known map[string]state.WorkAlertMark, workbenchOnly bool,
	away bool, stamp time.Time,
) error {
	afterAt, afterKey, err := noticeWatermark(c.Store, stamp)
	if err != nil {
		return err
	}
	for {
		page, err := notifyrules.EventsAfter(ctx, c.DB, afterAt, afterKey, noticePage)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		var keys []string
		pushing := map[string]bool{}
		for _, e := range page {
			k, ok := notifyrules.Lookup(e.KindID)
			if !ok || !k.PhoneCapable || (workbenchOnly && k.Category != "agents") {
				continue
			}
			key := noticeKey(e.Key)
			if _, seen := known[key]; seen {
				continue
			}
			keys = append(keys, key)
			if noticePushes(ctx, c, e, away, stamp) {
				pushing[key] = true
			}
		}
		if len(keys) > 0 {
			if _, _, err := c.Store.NoteWorkAlerts(ctx, keys, pushing, stamp); err != nil {
				return err
			}
		}
		last := page[len(page)-1]
		afterAt, afterKey = last.CreatedAt, last.Key
		if err := c.Store.SetMeta(state.MetaNoticeWatermark, last.CreatedAt.UTC().Format(notifyrules.EventTimeLayout)+"\x00"+last.Key); err != nil {
			return err
		}
		if len(page) < noticePage {
			return nil
		}
	}
}

// noticePushes is whether a phone-capable row pushes at its first sight:
// fresh, delivered by the rules (nil = deliver) and the owner away.
func noticePushes(ctx context.Context, c WorkAlertConfig, e notifyrules.Event, away bool, stamp time.Time) bool {
	if stamp.Sub(e.CreatedAt) > alerts.Freshness || !away {
		return false
	}
	return c.Notify == nil || c.Notify.Phone(ctx, e.KindID, stamp).Deliver
}

// noticeWatermark is the position after which the outbox is unread: the
// start when none is stored. An unreadable value restarts at stamp, so a
// row decided before is never pushed twice (rows emitted before stamp are
// passed unseen).
func noticeWatermark(st *state.Store, stamp time.Time) (time.Time, string, error) {
	raw, ok, err := st.Meta(state.MetaNoticeWatermark)
	if err != nil || !ok {
		return time.Time{}, "", err
	}
	t, key, readable := parseNoticeWatermark(raw)
	if !readable {
		log.Printf("hub: notice watermark unreadable, restarting at now")
		return stamp, "", nil
	}
	return t, key, nil
}

// parseNoticeWatermark splits a stored watermark into its created_at and
// key; readable is false for a value of another form.
func parseNoticeWatermark(raw string) (at time.Time, key string, readable bool) {
	text, key, found := strings.Cut(raw, "\x00")
	if !found {
		return time.Time{}, "", false
	}
	at, err := time.Parse(notifyrules.EventTimeLayout, text)
	return at, key, err == nil
}

// noticePayload is a notice's alert: its kind and category, the producer's
// title and body clipped like a session's and an alert body, and its
// deeplink unchanged.
func noticePayload(e notifyrules.Event, k notifyrules.Kind, key string) secure.WorkAlertFields {
	title, _ := clipText(e.Title, alertMaxSession)
	body, _ := clipText(e.Body, alertMaxBody)
	return secure.WorkAlertFields{Event: EventNotice, Key: key, KindID: k.ID, Category: k.Category,
		Title: title, Body: body, Deeplink: e.Deeplink}
}
