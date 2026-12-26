package hub

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/chatstore"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/slices/sources"
	"watchtower/internal/logcanary"
	"watchtower/internal/notify"
)

// TestHubWiring_NotifyRuleReachesEveryGate: in a running hub on the relay,
// the owner's notification rules (read from watchtower.db) reach the three
// places that decide for the phone: the pusher's away check (phone_mode
// always pushes while the owner sits at the Mac; away mode settles the same
// push owner_back), the ask_alert source (a Pause mutes a new ask) and the
// chat push watch (a Pause drops a chat answer).
func TestHubWiring_NotifyRuleReachesEveryGate(t *testing.T) {
	bubble(t, func(t *testing.T) {
		d, project := fileDB(t)
		ctx := context.Background()
		settings := func(p notify.SettingsPatch) {
			t.Helper()
			if err := notify.ApplySettings(ctx, d, p, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		always, away, on := notify.PhoneModeAlways, notify.PhoneModeAway, true
		settings(notify.SettingsPatch{PhoneMode: &always})

		logs := logcanary.Capture(t)
		var hr atomic.Pointer[hubRuntime]
		pr := startPushRig(t, func(o *Options) {
			o.DB = d
			o.away = &fixedAwayInput{away: false} // the owner sits at the Mac
			o.started = func(h *hubRuntime) { hr.Store(h) }
		})
		h := hr.Load()
		if h == nil || h.wiring == nil || h.wiring.notify == nil || h.push == nil {
			t.Fatal("the hub runs without its rule or its pusher")
		}

		// The pusher: phone mode always pushes at the Mac.
		pr.raise(workAlert("ask-always"))
		eventually(t, "the push under phone mode always", func() bool { return len(pr.srv.Alerts()) == 1 })
		// Away mode at the Mac: the same kind of push settles owner_back.
		settings(notify.SettingsPatch{PhoneMode: &away})
		pr.raise(workAlert("ask-always"), workAlert("ask-away"))
		settled := regexp.MustCompile(`push of ask-away to \S+: expired \(owner_back\)`)
		eventually(t, "ask-away settled owner_back", func() bool { return settled.MatchString(logs.String()) })
		if n := len(pr.srv.Alerts()); n != 1 {
			t.Fatalf("%d pushes, want only ask-always", n)
		}

		// The ask_alert source: under Pause (phone mode always, so the owner
		// reads away) a new ask is muted, not pushed.
		settings(notify.SettingsPatch{PhoneMode: &always, PausedPhone: &on})
		var alertSrc hubslices.Source
		for _, s := range h.wiring.set.Sources {
			if s.Kind() == hubslices.KindAskAlert {
				alertSrc = s
			}
		}
		if alertSrc == nil {
			t.Fatal("no ask_alert source in the hub's set")
		}
		created := pr.clock.Now().Add(time.Minute).UTC().Format(time.RFC3339)
		res, err := d.Exec(`INSERT INTO owner_asks (project_id, kind, title, payload, status, created_at)
VALUES (?, 'question', 'Which way?', '{}', 'open', ?)`, project, created)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		key := "ask-" + strconv.FormatInt(id, 10)
		items, err := alertSrc.Items(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.ID == key {
				t.Fatalf("%s published under Pause", key)
			}
		}
		_, marks, err := h.st.WorkAlertMarks(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := marks["muted-"+key]; !ok {
			t.Fatalf("%s not muted under Pause: %v", key, marks)
		}

		// The chat push watch holds the same rule and drops a paused answer.
		cp := h.chatPush.Load()
		if cp == nil {
			t.Fatal("no chat push watch")
		}
		if cp.rule != sources.NotifyRule(h.wiring.notify) {
			t.Fatal("the chat push watch reads another rule")
		}
		res, err = d.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('Release plan', 1, 1)`)
		if err != nil {
			t.Fatal(err)
		}
		conv, _ := res.LastInsertId()
		cp.turnEnded(conv, "turn-1", chatstore.StatusComplete)
		if !strings.Contains(logs.String(), "not sent: the notification rules refuse it (paused)") {
			t.Fatalf("the paused chat answer left no trace:\n%s", logs.String())
		}
	})
}
