package state

import (
	"database/sql"
	"fmt"
	"time"
)

// SavePhoneContacts stores the last contacts in one transaction: hubWide as
// hub_meta's MetaPhoneContactAt (skipped when zero), and each device's time
// as its last_contact_at, never moving one back. Ids match case-insensitively;
// an id no linked phone has is skipped. A zero hubWide with no devices opens
// no transaction.
func (s *Store) SavePhoneContacts(hubWide time.Time, devices map[string]time.Time) error {
	if hubWide.IsZero() && len(devices) == 0 {
		return nil
	}
	return s.write(func(tx *sql.Tx) error {
		if !hubWide.IsZero() {
			if err := SetMetaTx(tx, MetaPhoneContactAt, hubWide.UTC().Format(time.RFC3339)); err != nil {
				return err
			}
		}
		for id, at := range devices {
			if _, err := tx.Exec(`UPDATE devices SET last_contact_at = MAX(COALESCE(last_contact_at, 0), ?)
				WHERE device_id = ? COLLATE NOCASE`, toReal(at), id); err != nil {
				return fmt.Errorf("storing a phone's last contact: %w", err)
			}
		}
		return nil
	})
}
