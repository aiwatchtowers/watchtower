package guide

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
)

// Only scheduled Run uses this descriptor; explicit RunForWindow and optional
// reduce/team work do not acquire durable jobs. It contains no source content.
type peopleWindow struct {
	From      float64
	To        float64
	StartedAt time.Time
}

func (p *Pipeline) Preflight(ctx context.Context) error {
	return digest.Preflight(digest.WithSource(ctx, "people.batch"), p.generator)
}
func (p *Pipeline) windowPath() string {
	return filepath.Join(p.cfg.WorkspaceDir(), "people_pending_window.json")
}
func (p *Pipeline) scheduledWindow(claim bool, contexts ...context.Context) (float64, float64, time.Time, error) {
	from, to := p.currentWindow()
	now := time.Now()
	if !p.DeferredSchedule || !digest.RoutingEnabled(p.generator, contexts...) || p.ForceRegenerate {
		return from, to, now, nil
	}
	data, err := os.ReadFile(p.windowPath())
	if err == nil {
		var w peopleWindow
		if err := json.Unmarshal(data, &w); err != nil {
			return 0, 0, time.Time{}, fmt.Errorf("reading pending people window: %w", err)
		}
		if w.From <= 0 || w.To <= 0 || w.From >= w.To || w.StartedAt.IsZero() {
			return 0, 0, time.Time{}, fmt.Errorf("invalid pending people window")
		}
		return w.From, w.To, w.StartedAt, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return 0, 0, time.Time{}, fmt.Errorf("reading pending people window: %w", err)
	}
	if claim {
		data, err = json.Marshal(peopleWindow{from, to, now})
		if err == nil {
			err = fsutil.WriteFileAtomic(p.windowPath(), data, 0o600)
		}
		if err != nil {
			return 0, 0, time.Time{}, fmt.Errorf("saving pending people window: %w", err)
		}
	}
	return from, to, now, nil
}
func (p *Pipeline) runScheduledWindow(ctx context.Context) (int, error) {
	from, to, started, err := p.scheduledWindow(true, ctx)
	if err != nil {
		return 0, err
	}
	p.RunStartedAt = time.Time{}
	if p.DeferredSchedule && digest.RoutingEnabled(p.generator, ctx) && !p.ForceRegenerate {
		p.RunStartedAt = started
	}
	n, err := p.RunForWindow(ctx, from, to)
	// What is left of the window is in the waiting rows; kept open, it would
	// stand in for the next day's.
	if left, lerr := p.waitingPeople(false); lerr == nil && len(left) > 0 && left[0].from == from {
		if derr := p.dropPendingWindow(ctx); derr != nil {
			p.logger.Printf("people: %v", derr)
		}
	}
	return n, err
}

// AcknowledgeWindow is called only after the daemon durably writes its success
// stamp, or discards a window with no eligible input. A crash before
// acknowledgement reopens the same covered window. Nobody waits any more then.
func (p *Pipeline) AcknowledgeWindow(contexts ...context.Context) error {
	left, err := p.waitingPeople(false)
	if err != nil {
		return err
	}
	for _, w := range left {
		p.forgetWaiting(w)
	}
	return p.dropPendingWindow(contexts...)
}

func (p *Pipeline) dropPendingWindow(contexts ...context.Context) error {
	if !p.DeferredSchedule || !digest.RoutingEnabled(p.generator, contexts...) || p.ForceRegenerate {
		return nil
	}
	if err := os.Remove(p.windowPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clearing pending people window: %w", err)
	}
	return nil
}
