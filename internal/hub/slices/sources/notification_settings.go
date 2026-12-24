package sources

import (
	"context"
	"encoding/json"
	"fmt"

	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/wire"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// notificationSettingsRecordID is the one record's id:
// notification_settings-tower.
const notificationSettingsRecordID = "tower"

// NotificationSettingsRead reads the owner's notification settings as
// notifications.get answers them.
type NotificationSettingsRead func(ctx context.Context) (api.NotificationsState, error)

// NotificationSettingsFromTower reads notifications.get through the daemon's
// tower, as the hub (the Mac's screen reads the same command on the socket);
// nil without a tower.
func NotificationSettingsFromTower(t *tower.Tower) NotificationSettingsRead {
	if t == nil {
		return nil
	}
	return func(ctx context.Context) (api.NotificationsState, error) {
		resp := t.Call(ctx, api.Request{V: api.EnvelopeVersion, ID: "hub-notifications-get", Command: "notifications.get", Params: json.RawMessage(`{}`)},
			tower.Origin{Transport: "hub"})
		if resp.Status != api.StatusOK {
			code := api.RefusalCode("")
			if resp.Refusal != nil {
				code = resp.Refusal.Code
			}
			return api.NotificationsState{}, fmt.Errorf("hub: notifications.get answered %s %s", resp.Status, code)
		}
		var st api.NotificationsState
		if err := json.Unmarshal(resp.Result, &st); err != nil {
			return api.NotificationsState{}, fmt.Errorf("hub: notifications.get: %w", err)
		}
		return st, nil
	}
}

// NotificationSettings is the notification_settings slice: one record,
// notification_settings-tower, whose payload is the notifications.get result
// (the catalog with every kind's effective route, the global rules, the
// linked phones and whether the phone is limited to agent alerts). It is
// read on every Items call, with no rebuild gap: the read is two small
// tables, and the publisher saves only a changed payload. A failed read is
// the cycle's error, so the last published record stays.
func NotificationSettings(read NotificationSettingsRead) hubslices.Source {
	return notificationSettingsSource{read: read}
}

type notificationSettingsSource struct {
	read NotificationSettingsRead
}

func (notificationSettingsSource) Kind() hubslices.Kind { return hubslices.KindNotificationSettings }

func (s notificationSettingsSource) Items(ctx context.Context) ([]hubslices.Item, error) {
	st, err := s.read(ctx)
	if err != nil {
		return nil, err
	}
	b, err := wire.Marshal(st)
	if err != nil {
		return nil, err
	}
	return []hubslices.Item{{ID: notificationSettingsRecordID, Payload: b}}, nil
}
