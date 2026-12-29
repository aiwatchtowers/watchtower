//go:build darwin

package macload

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// barEvery is how often the bottom bar asks when it is the only viewer.
const barEvery = 5 * time.Second

// pacedReader reads this Mac and stamps each reading barEvery after the one
// before, so that back-to-back calls do the work of calls barEvery apart:
// one real reading each, none answered from the last sample. The caches are
// warm, which calls barEvery apart on an idle Mac do not have.
type pacedReader struct {
	reader Reader
	start  time.Time
	reads  atomic.Int64
	failed atomic.Int64
}

func (p *pacedReader) Read() (Counters, error) {
	c, err := p.reader.Read()
	if err != nil {
		p.failed.Add(1)
	}
	c.At = p.start.Add(time.Duration(p.reads.Add(1)) * barEvery)
	return c, err
}

// now is when the next reading is due.
func (p *pacedReader) now() time.Time {
	return p.start.Add(time.Duration(p.reads.Load()+1) * barEvery)
}

// BenchmarkGetOverSocket is the cost of one mac_load.get over the tower's
// socket: the daemon's side and a Go client's together, in CPU time (the
// cost gate of the bottom bar). Not in it: the daemon's own switch, which
// takes a mutex and checks the config file's version on each call.
func BenchmarkGetOverSocket(b *testing.B) {
	reader := &pacedReader{reader: NewReader(), start: time.Now()}
	service := NewService(Options{
		Reader: reader, History: OpenHistory(b.TempDir()),
		Enabled: func() bool { return true }, Now: reader.now, Logf: b.Logf,
	})
	// The earlier reading a first call would otherwise sleep to get.
	seed, err := reader.Read()
	if err != nil {
		b.Fatal(err)
	}
	service.live = seed
	var reg tower.Registry
	RegisterCommands(&reg, service)

	// Not b.TempDir(): with this benchmark's name in it, the socket's path
	// can be longer than macOS binds.
	dir, err := os.MkdirTemp("/tmp", "wt-macload-")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "tower.sock")
	stop, err := tower.Serve(b.Context(), path, tower.New(nil, tower.Options{Registry: &reg}))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(stop)
	conn, err := net.Dial("unix", path)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = conn.Close() })

	request, err := json.Marshal(api.Request{V: api.EnvelopeVersion, ID: "c", Command: "mac_load.get"})
	if err != nil {
		b.Fatal(err)
	}
	request = append(request, '\n')
	answers := bufio.NewReader(conn)
	get := func() []byte {
		if _, err := conn.Write(request); err != nil {
			b.Fatal(err)
		}
		line, err := answers.ReadBytes('\n')
		if err != nil {
			b.Fatal(err)
		}
		return line
	}

	// numbers fails the benchmark unless the answer carries a reading.
	numbers := func(line []byte) {
		var answer api.Response
		if err := json.Unmarshal(line, &answer); err != nil {
			b.Fatal(err)
		}
		if answer.Status != api.StatusOK {
			b.Fatalf("no numbers: %s", line)
		}
		var state api.MacLoadState
		if err := json.Unmarshal(answer.Result, &state); err != nil {
			b.Fatal(err)
		}
		if state.MemUsed == nil {
			b.Fatalf("no numbers: %s", line)
		}
	}

	// One call before the measured ones, to see that calls answer numbers.
	numbers(get())

	primed := reader.reads.Load()
	var last []byte
	before := cpuTime(b)
	for b.Loop() {
		last = get()
	}
	spent := cpuTime(b) - before
	if got := reader.reads.Load() - primed; got != int64(b.N) {
		b.Fatalf("%d readings for %d calls", got, b.N)
	}
	// A failed reading answers without numbers, which costs less.
	if failed := reader.failed.Load(); failed != 0 {
		b.Fatalf("%d of %d readings failed", failed, b.N)
	}
	numbers(last)
	b.ReportMetric(float64(spent.Microseconds())/float64(b.N), "cpu-µs/op")
}

// cpuTime is the user and system CPU time this process has used.
func cpuTime(b *testing.B) time.Duration {
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		b.Fatal(err)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}
