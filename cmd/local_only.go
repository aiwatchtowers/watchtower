package cmd

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
)

// localGuard puts the guard of On This Mac Only before cloud. With the main
// switch off the guard passes every call through.
func localGuard(cfg *config.Config, cloud digest.Generator) digest.Generator {
	noteLocalOnly(localOnlyPath(), cfg.AI.LocalOnly)
	sending := localSendingAt(cfg.DBPath())
	return localonly.Wrap(cfg, cloud, localonly.Deps{
		Settings:   localOnlySettings,
		Schema:     func(tag string) *jsonschema.Schema { return localCallSchemas()[tag] },
		HostWaits:  localHostWaits,
		Outage:     sending.outage,
		RecordSent: sending.record,
	})
}

// localSending reads the local model's outage and writes the list of what was
// sent because of it, straight in the workspace database at path. The file is
// opened on the first use only, as it is: a process that needs neither opens
// nothing, and none is created or migrated. A failed open is tried again next
// time. Until then, and in a database without the tables, nothing is sent.
type localSending struct {
	path     string
	mu       sync.Mutex
	database *db.DB
}

// localSendings holds one localSending a path: a process builds many guards.
var localSendings sync.Map

func localSendingAt(path string) *localSending {
	s, _ := localSendings.LoadOrStore(path, &localSending{path: path})
	return s.(*localSending)
}

func (s *localSending) open() (*db.DB, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.database == nil {
		d, err := db.OpenExistingRW(s.path, ledgerFallbackBusy)
		if err != nil {
			return nil, err
		}
		s.database = d
	}
	return s.database, nil
}

func (s *localSending) outage(context.Context) (localonly.Outage, bool, error) {
	d, err := s.open()
	if err != nil {
		return localonly.Outage{}, false, err
	}
	o, ok, err := d.LocalOutage()
	return localonly.Outage(o), ok, err
}

func (s *localSending) record(_ context.Context, e localonly.SentEntry) error {
	d, err := s.open()
	if err != nil {
		return err
	}
	return d.AddLocalSent(db.LocalSent{
		At: e.At, Tag: e.Tag, Sources: e.Sources, Provider: e.Provider, Reason: e.Reason,
		// The very text of ai_local_outage.since: the app compares the two.
		Outage: e.Outage.UTC().Format(time.RFC3339),
	})
}

// localCallSchemas is localReplySchemas without the reaction command: its
// fixed schema takes any tool's arguments, so the call brings the schema of
// the tool it offers (digest.WithReplySchema), and is refused without one.
var localCallSchemas = sync.OnceValue(func() map[string]*jsonschema.Schema {
	schemas := localReplySchemas()
	delete(schemas, prompts.ReactionCommand)
	return schemas
})

// localOnlySeenOn holds the paths of the config files this process has read
// with the switch on, until it reads one that loads and says off. Till then a
// file that does not say otherwise is an error: a file caught while something writes it is missing, empty or cut, and
// reads as the switch being off. The marker (config.LocalOnlyMarked) says the
// same to the processes that start later.
var localOnlySeenOn sync.Map

// localOnlyMarkerFailed holds the paths whose marker could not be written; it
// is logged once.
var localOnlyMarkerFailed sync.Map

func noteLocalOnly(path string, setting config.LocalOnlyConfig) {
	if !setting.Enabled {
		return
	}
	localOnlySeenOn.Store(path, true)
	if err := config.KeepLocalOnlyMarker(path); err != nil {
		if _, logged := localOnlyMarkerFailed.LoadOrStore(path, true); !logged {
			log.Printf("on this Mac only: %v", err)
		}
	}
}

func localOnlyWasOn(path string) bool {
	_, seen := localOnlySeenOn.Load(path)
	return seen || config.LocalOnlyMarked(path)
}

func localOnlyPath() string {
	if flagConfig != "" {
		return flagConfig
	}
	return defaultConfigPath()
}

// localOnlySettings reads the AI settings from the config file as they are
// now (config.ReadLocalOnly).
func localOnlySettings() (config.AIConfig, error) {
	path := localOnlyPath()
	ai, said, err := config.ReadLocalOnly(path, localOnlyWasOn(path))
	if err != nil {
		return config.AIConfig{}, fmt.Errorf("reading the On This Mac Only setting: %w", err)
	}
	if said && !ai.LocalOnly.Enabled {
		localOnlySeenOn.Delete(path)
	}
	noteLocalOnly(path, ai.LocalOnly)
	return ai, nil
}
