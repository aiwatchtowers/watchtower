package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"watchtower/internal/fsutil"
	"watchtower/internal/hub/logreason"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/wire"
	"watchtower/internal/macload"
	"watchtower/internal/tower/api"
)

const (
	// MacLoadRequestHold is how long a mac_load_request counts from when the
	// phone made it. The phone repeats it every minute while it looks.
	MacLoadRequestHold = 2 * time.Minute
	// macLoadPoints is the most points of a history record.
	macLoadPoints = 120
	// macLoadReadTimeout ends a read of the load that hangs.
	macLoadReadTimeout = 3 * time.Second

	macLoadNowID         = "now"
	macLoadHistoryPrefix = "history-"
)

// MacLoadOptions is what the mac_load source reads and where it keeps what it
// published.
type MacLoadOptions struct {
	Service *macload.Service
	// Path is the file of the last published payloads (phone.json).
	Path string
}

// MacLoad is the mac_load slice: mac_load-now (the mac_load.get result) and
// one mac_load-history-<period> for each period a phone asked for. Items
// returns the payloads as they are and never measures: the hub's timer
// refreshes them, and only while a request counts. They outlive a restart in
// a file, so the first cycle after one finds the same bytes and sends
// nothing. While the switch is off there are no records and no file.
type MacLoad struct {
	o    MacLoadOptions
	asks *ChatRequests[macload.Period]
	wake chan struct{}

	mu      sync.Mutex
	loaded  bool // the file was looked at
	dropped bool // off: nothing is kept, in memory or in the file
	unsaved bool
	kept    macLoadKept
	failing map[string]bool // the steps whose failure is already logged
}

// macLoadKept is phone.json.
type macLoadKept struct {
	Now     json.RawMessage                    `json:"now,omitempty"`
	History map[macload.Period]json.RawMessage `json:"history,omitempty"`
}

// NewMacLoad is the source; it reads nothing yet.
func NewMacLoad(o MacLoadOptions) *MacLoad {
	return &MacLoad{
		o: o, asks: NewChatRequests[macload.Period](), wake: make(chan struct{}, 1), failing: map[string]bool{},
	}
}

// On says whether the load is measured: the owner's switch is on and this
// machine can be read. Finding it off drops the requests, the payloads and
// the file.
func (m *MacLoad) On() bool {
	on := m.o.Service.Enabled() && !m.o.Service.Unsupported()
	m.mu.Lock()
	defer m.mu.Unlock()
	if on {
		m.dropped = false
		return true
	}
	if !m.dropped {
		m.asks.DropAll()
		if m.loaded {
			m.wakeTimer() // it forgets when it last did what
		}
		m.kept, m.loaded, m.unsaved = macLoadKept{}, false, false
		err := os.Remove(m.o.Path)
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		m.note("removing the phone's copy", err)
		m.dropped = err == nil
	}
	return false
}

// Request notes that a phone asked for p at at. It ends by wall time: a
// Mac's sleep counts too.
func (m *MacLoad) Request(p macload.Period, at time.Time) {
	m.asks.Request(p, at.Round(0).Add(MacLoadRequestHold))
	m.wakeTimer()
}

func (m *MacLoad) wakeTimer() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Wake receives when the timer must look again: after a Request, and once
// what was published is dropped.
func (m *MacLoad) Wake() <-chan struct{} { return m.wake }

// Asked are the periods whose requests still count at now, none while off.
func (m *MacLoad) Asked(now time.Time) []macload.Period {
	if !m.On() {
		return nil
	}
	return m.asks.Active(now)
}

// RefreshNow measures the load for mac_load-now. A failed reading keeps the
// last numbers: the phone shows their age.
func (m *MacLoad) RefreshNow(ctx context.Context) (changed bool) {
	if !m.On() {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, macLoadReadTimeout)
	defer cancel()
	sample, on, err := m.o.Service.Live(ctx)
	if err != nil || !on {
		return false // the minute loop logs why the counters cannot be read
	}
	payload, err := wire.Marshal(macload.StateOf(sample))
	return m.keep("the load now", err, func() { m.kept.Now = payload })
}

// RefreshHistory reads the chart of p for mac_load-history-<p>. A failed read
// keeps the last one.
func (m *MacLoad) RefreshHistory(p macload.Period) (changed bool) {
	if !m.On() {
		return false
	}
	var payload []byte
	series, err := m.o.Service.Load(p, macLoadPoints)
	if err == nil {
		payload, err = macLoadHistoryPayload(p, series)
	}
	return m.keep("the history", err, func() {
		if m.kept.History == nil {
			m.kept.History = map[macload.Period]json.RawMessage{}
		}
		m.kept.History[p] = payload
	})
}

func macLoadHistoryPayload(p macload.Period, s macload.Series) ([]byte, error) {
	return wire.Marshal(struct {
		Period macload.Period `json:"period"`
		api.MacLoadHistory
	}{p, macload.HistoryOf(s)})
}

// keep runs set over what is kept, unless err or the switch went off since.
func (m *MacLoad) keep(step string, err error, set func()) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.note(step, err)
	if err != nil || m.dropped {
		return false
	}
	_ = m.load() // logged; what was just read counts without it
	set()
	m.loaded, m.unsaved = true, true
	return true
}

func (*MacLoad) Kind() hubslices.Kind { return hubslices.KindMacLoad }

func (m *MacLoad) Items(context.Context) ([]hubslices.Item, error) {
	if !m.On() {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.load(); err != nil {
		// Not the phone's whole data is late, only this section.
		return nil, fmt.Errorf("%w: %w", hubslices.ErrKeepPublished, err)
	}
	var items []hubslices.Item
	if m.kept.Now != nil {
		items = append(items, hubslices.Item{ID: macLoadNowID, Payload: slices.Clone(m.kept.Now)})
	}
	for _, p := range macload.Periods {
		if payload, ok := m.kept.History[p]; ok {
			items = append(items, hubslices.Item{ID: macLoadHistoryPrefix + string(p), Payload: slices.Clone(payload)})
		}
	}
	return items, nil
}

// load takes what the last daemon published, once. Without a readable file
// the newest collected minute stands for the load now, with its own time. A
// history that cannot be read is an error, and the next call tries again: no
// records would delete the phone's. A damaged file is only logged.
func (m *MacLoad) load() error {
	if m.loaded {
		return nil
	}
	kept, err := readMacLoadKept(m.o.Path)
	m.note("reading the phone's copy", err)
	if kept.Now != nil || len(kept.History) > 0 {
		m.kept, m.loaded = kept, true
		return nil
	}
	sample, ok, err := m.o.Service.Newest()
	var now []byte
	if err == nil && ok {
		now, err = wire.Marshal(macload.StateOf(sample))
	}
	m.note("the newest minute", err)
	if err != nil {
		return err
	}
	m.kept.Now, m.unsaved, m.loaded = now, ok, true
	return nil
}

// readMacLoadKept reads the file. A missing one, or one without a payload,
// gives nothing kept; one that cannot be read, or of which any part is not a
// payload, is an error. Charts may be there without the load now.
func readMacLoadKept(path string) (macLoadKept, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return macLoadKept{}, nil
	}
	if err != nil {
		return macLoadKept{}, err
	}
	var kept macLoadKept
	if err := json.Unmarshal(data, &kept); err != nil {
		return macLoadKept{}, err
	}
	if kept.Now != nil {
		var now api.MacLoadState
		if err := json.Unmarshal(kept.Now, &now); err != nil {
			return macLoadKept{}, err
		}
		if now.At == "" {
			return macLoadKept{}, errors.New("the load now has no time")
		}
	}
	for p, payload := range kept.History {
		if !slices.Contains(macload.Periods, p) {
			return macLoadKept{}, errors.New("unknown period")
		}
		var h api.MacLoadHistory
		if err := json.Unmarshal(payload, &h); err != nil {
			return macLoadKept{}, err
		}
		if h.End == "" {
			return macLoadKept{}, errors.New("a chart has no end")
		}
	}
	return kept, nil
}

// Save writes the kept payloads to the file, if they changed since.
func (m *MacLoad) Save() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.unsaved {
		return
	}
	data, err := json.Marshal(m.kept)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(m.o.Path), 0o700)
	}
	if err == nil {
		err = fsutil.WriteFileAtomic(m.o.Path, data, 0o600)
	}
	m.note("keeping the phone's copy", err)
	m.unsaved = err != nil
}

// note logs the first failure of a step, and again only after it worked.
func (m *MacLoad) note(step string, err error) {
	if err != nil && !m.failing[step] {
		log.Printf("hub: mac load: %s failed (%s)", step, logreason.With(errClass(err), err))
	}
	m.failing[step] = err != nil
}
