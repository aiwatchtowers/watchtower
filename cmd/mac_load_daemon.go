package cmd

import (
	"context"
	"log"
	"path/filepath"
	"sync"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/macload"
)

// newMacLoad is the daemon's one Mac load service: the tower's mac_load
// commands and the hub ask it, startMacLoad runs its minute loop.
func newMacLoad(cfg *config.Config, logger *log.Logger) *macload.Service {
	sw := &macLoadSwitch{path: flagConfig, load: config.Load, logf: logger.Printf, now: time.Now, on: cfg.MacLoad.Enabled}
	return macload.NewService(macload.Options{
		Reader:  macload.NewReader(),
		History: macload.OpenHistory(filepath.Join(cfg.WorkspaceDir(), macload.DirName)),
		Enabled: sw.enabled,
		Now:     time.Now,
		Logf:    logger.Printf,
	})
}

// startMacLoad runs s's minute loop until the returned stop, which waits for
// it.
func startMacLoad(ctx context.Context, s *macload.Service) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

// macLoadRetryEvery is the least time between two tries of a config that did
// not load.
const macLoadRetryEvery = time.Minute

// macLoadSwitch reads mac_load.enabled from the config file, again only when
// the file changed: a viewer asks every 2 seconds. A file that did not load
// is also tried again each minute: the reason may lie outside it.
type macLoadSwitch struct {
	path string
	load func(string) (*config.Config, error)
	logf func(string, ...any)
	now  func() time.Time

	mu      sync.Mutex
	version string // of the file last read, also when it did not load
	on      bool
	retryAt time.Time       // zero once the file loaded
	logged  map[string]bool // the failure classes logged since it last loaded
}

// enabled keeps the last value while the file is missing or unreadable.
func (s *macLoadSwitch) enabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	version := routingSavedVersion(s.path)
	if version == "" {
		return s.on
	}
	retry := !s.retryAt.IsZero() && !s.now().Before(s.retryAt)
	if version == s.version && !retry {
		return s.on
	}
	s.version = version
	cfg, err := s.load(s.path)
	if err != nil {
		s.retryAt = s.now().Add(macLoadRetryEvery)
		if class := errorClass(err); !s.logged[class] {
			if s.logged == nil {
				s.logged = map[string]bool{}
			}
			s.logged[class] = true
			s.logf("mac load: the config did not load (%s); the switch stays as it was", class)
		}
		return s.on
	}
	s.retryAt, s.logged = time.Time{}, nil
	s.on = cfg.MacLoad.Enabled
	return s.on
}
