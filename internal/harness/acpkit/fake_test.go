package acpkit

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/harness/acpkit/acpkittest"
)

const (
	secret = `s3cret-"env"-value`
	burst  = acpkittest.Burst
)

func TestMain(m *testing.M) {
	s := os.Getenv(acpkittest.EnvScenario)
	if s == "parent" {
		runParent()
	}
	acpkittest.Main(s)
	os.Exit(m.Run())
}

// runParent is a host that gets SIGKILLed with a Conn open.
func runParent() {
	acpkittest.Tether()
	_, err := Start(ctxForever, Spec{
		Argv: []string{os.Args[0]},
		Env:  append(os.Environ(), acpkittest.EnvScenario+"=ok"),
	})
	if err != nil {
		panic(err)
	}
	fmt.Println("ready")
	select {}
}

// watch is the test's end of a fake agent.
type watch struct {
	t     *testing.T
	fake  *acpkittest.Fake
	lines <-chan string // closed when every process of the agent is gone
	agent int
	pids  []int
}

func newWatch(t *testing.T) *watch {
	t.Helper()
	f := acpkittest.New(t)
	return &watch{t: t, fake: f, lines: f.Lines}
}

func (w *watch) note(line string) {
	kind, rest, _ := strings.Cut(line, " ")
	if pid, err := strconv.Atoi(rest); err == nil {
		w.pids = append(w.pids, pid)
		if kind == "agent" {
			w.agent = pid
		}
	}
}

// until reads on to the first line containing want.
func (w *watch) until(want string) string {
	w.t.Helper()
	for line := range w.lines {
		w.note(line)
		if strings.Contains(line, want) {
			return line
		}
	}
	w.t.Fatalf("the agent never reported %q", want)
	return ""
}

// gone waits for the end of every process of the agent and checks that the
// agent itself is reaped. It returns the rest of the report.
func (w *watch) gone() []string {
	w.t.Helper()
	var rest []string
	for line := range w.lines {
		w.note(line)
		rest = append(rest, line)
	}
	if w.agent == 0 {
		w.t.Fatal("the agent never ran")
	}
	if _, err := syscall.Wait4(w.agent, nil, syscall.WNOHANG, nil); err != syscall.ECHILD {
		w.t.Errorf("the agent is not reaped: wait4 = %v", err)
	}
	return rest
}

// spec never runs into its grace: a test of that path sets its own.
func (w *watch) spec(scenario string) Spec {
	return Spec{
		Grace: time.Hour,
		Argv:  w.fake.Argv(scenario),
		Env:   append(os.Environ(), acpkittest.EnvSecret+"="+secret),
	}
}
