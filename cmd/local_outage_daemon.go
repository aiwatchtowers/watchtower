package cmd

import (
	"log"
	"time"

	"watchtower/internal/aoh/link"
	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/localonly"
)

// wireLocalOutage gives the daemon the count of how long the local model has
// been missing. The daemon alone writes it.
func wireLocalOutage(d *daemon.Daemon, database *db.DB, logger *log.Logger) {
	w := newOutageWatch(database, logger)
	// Daemon.Run resets it too, but the tower's socket and the hub start before
	// that, and their work can call a model.
	w.Reset()
	d.SetLocalOutage(w)
}

func newOutageWatch(database *db.DB, logger *log.Logger) *localonly.OutageWatch {
	return &localonly.OutageWatch{
		Settings: localOnlySettings,
		// Asked on every look: a link can appear while the daemon runs.
		Allowed: func(ai config.AIConfig) bool { return localonly.SendingAllowed(ai) && !localHostWaits() },
		Check:   localserver.Registered().CheckOnThisMac,
		Save:    func(o localonly.Outage) error { return database.SaveLocalOutage(db.LocalOutage(o)) },
		Extend: func(o localonly.Outage, seen time.Time) (bool, error) {
			return database.ExtendLocalOutage(db.LocalOutage(o), seen)
		},
		Clear: database.ClearLocalOutage,
		Now:   time.Now,
		Logf:  logger.Printf,
	}
}

// localHostWaits reports whether ticked data always waits on this host: it is
// the always-on host, or its link cannot be read and it may be one.
// aohOnAlwaysOnHost takes that doubt for a no.
func localHostWaits() bool {
	dir, err := hubDir()
	if err != nil {
		return true
	}
	st, linked, err := link.Load(dir)
	return err != nil || (linked && st.Role != link.RolePrimary)
}
