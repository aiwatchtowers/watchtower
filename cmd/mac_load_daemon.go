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
	sw := &macLoadSwitch{path: flagConfig, load: config.Load, logf: logger.Printf, on: cfg.MacLoad.Enabled}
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

// macLoadSwitch reads mac_load.enabled from the config file, again only when
// the file changed: a viewer asks every 2 seconds.
type macLoadSwitch struct {
	path string
	load func(string) (*config.Config, error)
	logf func(string, ...any)

	mu      sync.Mutex
	version string // of the file last read, also when it did not load
	on      bool
}

// enabled keeps the last value while the file is missing or unreadable.
func (s *macLoadSwitch) enabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	version := routingSavedVersion(s.path)
	if version == "" || version == s.version {
		return s.on
	}
	s.version = version
	cfg, err := s.load(s.path)
	if err != nil {
		s.logf("mac load: the config did not load (%s); the switch stays as it was", errorClass(err))
		return s.on
	}
	s.on = cfg.MacLoad.Enabled
	return s.on
}
