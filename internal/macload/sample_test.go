package macload

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

const mb = 1_000_000

// reading is a full Counters taken at at.
func reading(at time.Time, busy, total, read, written uint64) Counters {
	return Counters{
		At:      at,
		CPUBusy: new(busy), CPUTotal: new(total),
		MemUsed: new(uint64(8)), MemTotal: new(uint64(16)), SwapUsed: new(uint64(1)),
		Pressure: PressureWarning,
		DiskFree: new(uint64(40)), DiskTotal: new(uint64(100)),
		DiskRead: new(read), DiskWritten: new(written),
	}
}

func TestBetween(t *testing.T) {
	start := time.Now()
	later := start.Add(10 * time.Second)
	prev := reading(start, 100, 1000, 10*mb, 5*mb)

	without := func(c Counters, drop func(*Counters)) Counters {
		drop(&c)
		return c
	}
	next := reading(later, 130, 1100, 30*mb, 10*mb)

	tests := []struct {
		name               string
		prev, cur          Counters
		cpu, read, written *float64
	}{
		{"both readings whole", prev, next, new(30.0), new(2.0 * mb), new(0.5 * mb)},
		{"no reading before", Counters{}, next, nil, nil, nil},
		{"idle", prev, reading(later, 100, 1100, 10*mb, 5*mb), new(0.0), new(0.0), new(0.0)},
		{"fully busy", prev, reading(later, 200, 1100, 10*mb, 5*mb), new(100.0), new(0.0), new(0.0)},
		{"total ticks unchanged", prev, reading(later, 100, 1000, 30*mb, 10*mb), nil, new(2.0 * mb), new(0.5 * mb)},
		{"total ticks went back", prev, reading(later, 130, 900, 30*mb, 10*mb), nil, new(2.0 * mb), new(0.5 * mb)},
		{"busy ticks went back", prev, reading(later, 90, 1100, 30*mb, 10*mb), nil, new(2.0 * mb), new(0.5 * mb)},
		{"busy grew more than total", prev, reading(later, 130, 1020, 30*mb, 10*mb), nil, new(2.0 * mb), new(0.5 * mb)},
		{"read bytes went back", prev, reading(later, 130, 1100, 9*mb, 10*mb), new(30.0), nil, new(0.5 * mb)},
		{"written bytes went back", prev, reading(later, 130, 1100, 30*mb, 4*mb), new(30.0), new(2.0 * mb), nil},
		{"same moment", prev, reading(start, 130, 1100, 30*mb, 10*mb), nil, nil, nil},
		{"earlier moment", prev, reading(start.Add(-time.Second), 130, 1100, 30*mb, 10*mb), nil, nil, nil},
		{"90 s apart", prev, reading(start.Add(90*time.Second), 130, 1100, 100*mb, 95*mb), new(30.0), new(1.0 * mb), new(1.0 * mb)},
		{"more than 90 s apart", prev, reading(start.Add(90*time.Second+1), 130, 1100, 30*mb, 10*mb), nil, nil, nil},
		{"busy ticks unread", prev, without(next, func(c *Counters) { c.CPUBusy = nil }), nil, new(2.0 * mb), new(0.5 * mb)},
		{"total ticks unread before", without(prev, func(c *Counters) { c.CPUTotal = nil }), next, nil, new(2.0 * mb), new(0.5 * mb)},
		{"read bytes unread before", without(prev, func(c *Counters) { c.DiskRead = nil }), next, new(30.0), nil, new(0.5 * mb)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The rest comes from cur alone, whatever prev was.
			assert.Equal(t, Sample{
				At:  tt.cur.At,
				CPU: tt.cpu, ReadPerSecond: tt.read, WrittenPerSecond: tt.written,
				MemUsed: tt.cur.MemUsed, MemTotal: tt.cur.MemTotal, SwapUsed: tt.cur.SwapUsed,
				Pressure: tt.cur.Pressure,
				DiskFree: tt.cur.DiskFree, DiskTotal: tt.cur.DiskTotal,
			}, Between(tt.prev, tt.cur))
		})
	}
}

func TestBetween_UnreadFieldsStayAbsent(t *testing.T) {
	at := time.Now()
	assert.Equal(t, Sample{At: at}, Between(Counters{At: at.Add(-time.Second)}, Counters{At: at}))
}
