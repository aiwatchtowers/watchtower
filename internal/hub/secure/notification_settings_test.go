package secure

import "testing"

// TestNotificationSettingsKind_Sealed: notification_settings is a data kind
// the Sealer seals (the phone's notification settings).
func TestNotificationSettingsKind_Sealed(t *testing.T) {
	s := NewSealer(newKeySource(t))
	if _, err := s.Data("dz", "notification_settings-tower", "", []byte(`{"linked_phones":1}`), nil, ""); err != nil {
		t.Fatalf("notification_settings-tower refused: %v", err)
	}
}
