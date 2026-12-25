package cmd

import (
	"log"
	"time"

	"watchtower/internal/aoh/link"
	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/localonly"
	"watchtower/internal/ollama"
)

// wireLocalOutage gives the daemon the count of how long the local model has
// been missing. The daemon alone writes it.
func wireLocalOutage(d *daemon.Daemon, database *db.DB, logger *log.Logger) {
	d.SetLocalOutage(newOutageWatch(database, logger).Run)
}

func newOutageWatch(database *db.DB, logger *log.Logger) *localonly.OutageWatch {
	return &localonly.OutageWatch{
		Settings: localOnlySettings,
		// Asked on every look: a link can appear while the daemon runs.
		Allowed: func(ai config.AIConfig) bool { return localonly.SendingAllowed(ai) && !localHostWaits() },
		Check:   ollama.CheckOnThisMac,
		Load: func() (localonly.Outage, bool, error) {
			o, ok, err := database.LocalOutage()
			return localonly.Outage(o), ok, err
		},
		Save:  func(o localonly.Outage) error { return database.SaveLocalOutage(db.LocalOutage(o)) },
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
