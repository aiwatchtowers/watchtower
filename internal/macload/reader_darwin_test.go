//go:build darwin

package macload

import (
	"math"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestTickTotal(t *testing.T) {
	tests := []struct {
		name string
		raw  []uint32
		want []uint64
	}{
		{"grows with the counter", []uint32{100, 130, 130}, []uint64{100, 130, 130}},
		{"runs on through a 32-bit wrap", []uint32{math.MaxUint32 - 9, 20}, []uint64{math.MaxUint32 - 9, math.MaxUint32 + 21}},
		{"a small step back is not a wrap", []uint32{100, 98, 110}, []uint64{100, 98, 110}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var total tickTotal
			for i, raw := range tt.raw {
				assert.Equal(t, tt.want[i], total.advance(raw), "reading %d", i)
			}
		})
	}
}

// A state's counter wraps between two readings; the CPU number stays right.
func TestTickTotal_WrapKeepsCPU(t *testing.T) {
	var busy, idle tickTotal
	read := func(at time.Time, rawBusy, rawIdle uint32) Counters {
		b, i := busy.advance(rawBusy), idle.advance(rawIdle)
		return Counters{At: at, CPUBusy: new(b), CPUTotal: new(b + i)}
	}
	start := time.Now()
	prev := read(start, math.MaxUint32-9, 500)
	cur := read(start.Add(2*time.Second), 20, 570)
	assert.Equal(t, new(30.0), Between(prev, cur).CPU)
}

func TestReader_ReadsThisMac(t *testing.T) {
	r := NewReader()
	first, err := r.Read()
	require.NoError(t, err)

	require.NotNil(t, first.CPUBusy)
	require.NotNil(t, first.CPUTotal)
	assert.LessOrEqual(t, *first.CPUBusy, *first.CPUTotal)
	require.NotNil(t, first.MemUsed)
	require.NotNil(t, first.MemTotal)
	assert.Positive(t, *first.MemUsed)
	assert.LessOrEqual(t, *first.MemUsed, *first.MemTotal)
	assert.NotNil(t, first.SwapUsed)
	assert.Contains(t, []Pressure{PressureNormal, PressureWarning, PressureCritical}, first.Pressure)
	require.NotNil(t, first.DiskFree)
	require.NotNil(t, first.DiskTotal)
	assert.LessOrEqual(t, *first.DiskFree, *first.DiskTotal)

	second, err := r.Read()
	require.NoError(t, err)
	require.NotNil(t, second.CPUTotal)
	assert.GreaterOrEqual(t, *second.CPUTotal, *first.CPUTotal)
	assert.True(t, second.At.After(first.At))
}

func TestReader_ReadsDriveBytes(t *testing.T) {
	c, err := NewReader().Read()
	require.NoError(t, err)
	require.Equal(t, c.DiskRead == nil, c.DiskWritten == nil, "one sum without the other")
	if c.DiskRead == nil {
		vm, err := unix.SysctlUint32("kern.hv_vmm_present")
		require.NoError(t, err)
		require.EqualValues(t, 1, vm, "no drive bytes on a real Mac")
		t.Skip("no drive bytes: a VM whose every drive is virtual")
	}
	// This Mac started from one of these drives.
	assert.Positive(t, *c.DiskRead)
}

func TestOrNothingRead(t *testing.T) {
	at := time.Now()
	c, err := orNothingRead(Counters{At: at})
	require.ErrorIs(t, err, errNothingRead)
	assert.Equal(t, Counters{At: at}, c)

	for name, c := range map[string]Counters{
		"one number":    {At: at, SwapUsed: new(uint64(0))},
		"pressure only": {At: at, Pressure: PressureNormal},
	} {
		got, err := orNothingRead(c)
		require.NoError(t, err, name)
		assert.Equal(t, c, got, name)
	}
}

func TestReader_ConcurrentReads(t *testing.T) {
	r := NewReader()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				_, err := r.Read()
				assert.NoError(t, err)
			}
		})
	}
	wg.Wait()
}

func BenchmarkRead(b *testing.B) {
	r := NewReader()
	for b.Loop() {
		if _, err := r.Read(); err != nil {
			b.Fatal(err)
		}
	}
}
