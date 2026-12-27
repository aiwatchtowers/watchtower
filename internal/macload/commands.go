package macload

import (
	"context"
	"errors"
	"math"
	"time"

	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

const (
	// maxPoints is the most points mac_load.history answers.
	maxPoints = 180
	// liveTimeout ends a read that hangs. The socket does not end a call
	// when its client leaves.
	liveTimeout = 3 * time.Second
)

const (
	sentenceNoMac    = "Couldn't show the load: Watchtower can measure it only on a Mac."
	sentenceNoPeriod = "Couldn't show the load: there is no such period."
	sentenceNoAnswer = "Couldn't show the load: this Mac's numbers can't be read right now."
)

// commands are the handlers; s is nil when this process does not measure.
type commands struct{ s *Service }

// RegisterCommands registers mac_load.get and mac_load.history. With a nil
// service both are refused as unsupported.
func RegisterCommands(r *tower.Registry, s *Service) {
	c := commands{s: s}
	tower.Register(r, "mac_load.get", c.get, tower.Spec{Read: true})
	tower.Register(r, "mac_load.history", c.history, tower.Spec{Read: true})
}

func (c commands) get(ctx context.Context, _ *tower.Ctx, _ api.MacLoadGetRequest) (api.MacLoadState, error) {
	if c.s == nil {
		return api.MacLoadState{}, tower.Refuse(api.CodeUnsupported, sentenceNoMac)
	}
	ctx, cancel := context.WithTimeout(ctx, liveTimeout)
	defer cancel()
	sample, on, err := c.s.Live(ctx)
	switch {
	case errors.Is(err, ErrUnsupported):
		return api.MacLoadState{}, tower.Refuse(api.CodeUnsupported, sentenceNoMac)
	case err != nil:
		// Refused rather than failed: a failure is logged, and a viewer asks
		// every 2 seconds. Run logs the reader's errors.
		return api.MacLoadState{}, tower.Refuse(api.CodeUnsupported, sentenceNoAnswer)
	case !on:
		return api.MacLoadState{}, nil
	}
	return StateOf(sample), nil
}

func (c commands) history(ctx context.Context, _ *tower.Ctx, req api.MacLoadHistoryRequest) (api.MacLoadHistory, error) {
	if c.s == nil {
		return api.MacLoadHistory{}, tower.Refuse(api.CodeUnsupported, sentenceNoMac)
	}
	period := Period(req.Period)
	switch period {
	case PeriodHour, PeriodDay, PeriodWeek, PeriodYear:
	default:
		return api.MacLoadHistory{}, tower.Refuse(api.CodeUnsupported, sentenceNoPeriod)
	}
	if !c.s.Enabled() {
		return api.MacLoadHistory{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, liveTimeout)
	defer cancel()
	if !c.s.canRead(ctx) {
		return api.MacLoadHistory{}, tower.Refuse(api.CodeUnsupported, sentenceNoMac)
	}
	series, err := c.s.Load(period, maxPoints)
	if err != nil {
		return api.MacLoadHistory{}, err
	}
	return HistoryOf(series), nil
}

// StateOf is a live sample as clients get it.
func StateOf(s Sample) api.MacLoadState {
	return api.MacLoadState{
		Enabled: true, At: timeText(s.At), CPUPercent: rounded(s.CPU),
		MemUsed: whole(s.MemUsed), MemTotal: whole(s.MemTotal), SwapUsed: whole(s.SwapUsed),
		MemPressure: string(s.Pressure),
		DiskFree:    whole(s.DiskFree), DiskTotal: whole(s.DiskTotal),
	}
}

// HistoryOf is a series as clients get it.
func HistoryOf(s Series) api.MacLoadHistory {
	h := api.MacLoadHistory{
		Enabled: true, Start: timeText(s.Start), End: timeText(s.End),
		StepSeconds: int(s.Step / time.Second),
		Points:      make([]api.MacLoadPoint, 0, len(s.Points)),
	}
	for _, p := range s.Points {
		h.Points = append(h.Points, api.MacLoadPoint{
			At: timeText(p.At), CPUPercent: rounded(p.CPU), CPUPeak: rounded(p.CPUPeak),
			MemUsed: whole(p.MemUsed), SwapUsed: whole(p.SwapUsed),
			DiskUsedPercent: rounded(percent(growth(p.DiskFree, p.DiskTotal), p.DiskTotal)),
			ReadPerSecond:   nearest(p.ReadPerSecond), WrittenPerSecond: nearest(p.WrittenPerSecond),
		})
	}
	return h
}

func timeText(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// rounded keeps one decimal of a percentage: a phone's record holds many.
func rounded(percent *float64) *float64 {
	if percent == nil {
		return nil
	}
	return new(math.Round(*percent*10) / 10)
}

func whole(bytes *uint64) *int64 {
	if bytes == nil {
		return nil
	}
	return new(int64(*bytes))
}

func nearest(bytes *float64) *int64 {
	if bytes == nil {
		return nil
	}
	return new(int64(math.Round(*bytes)))
}
