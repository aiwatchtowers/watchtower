package hub

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/policy"
	"watchtower/internal/watchmangoal"
)

// The runner and the wiring of the messages the Mac took from a phone (spec
// 2026-12-29-watchman-manager 6.3, handlers/taken_turns.go).

func (g *tuneRunnerRig) startTaken(conv int64, turn string, takenAt time.Time) (handlers.TuneStart, error) {
	return g.r.Start(context.Background(), handlers.TuneTurn{ConversationID: conv, ContextType: "inbox_tuning", ContextID: "7", TurnID: turn, Text: "x",
		Device: "phone-A", TakenAt: takenAt})
}

func TestTuneRunner_TimingErrorDoesNotStopTheTurn(t *testing.T) {
	g := newTuneRunnerRig(t)
	release := g.fifo("hub-started-1")
	var got []state.LatencySample
	g.r.c.Latency = func(s []state.LatencySample) error {
		got = append(got, s...)
		g.mu.Lock()
		g.now = g.now.Add(2 * time.Second)
		g.mu.Unlock()
		return errors.New("disk full")
	}
	start := g.now
	st, err := g.startTaken(5, "hub-started-1", start.Add(-1500*time.Millisecond))
	if err != nil || !st.Started || st.OwnerMessageID != 41 {
		t.Fatalf("%+v %v", st, err)
	}
	release()
	g.bg.Wait()
	if g.r.Notice(5) == "" {
		t.Fatal("the turn's events were not read to their end")
	}
	want := []state.LatencySample{
		{At: start, Transport: state.TransportMac, Step: state.StepTakenStarted, Kind: "tune_turn", MS: 1500},
		{At: start.Add(2 * time.Second), Transport: state.TransportMac, Step: state.StepStartedText, Kind: "tune_turn", MS: 2000},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("samples %+v, want %+v", got, want)
	}
	// Any other turn has no taken time.
	release = g.fifo("hub-started-2")
	if st, err := g.start(5, "hub-started-2"); err != nil || !st.Started {
		t.Fatalf("%+v %v", st, err)
	}
	release()
	g.bg.Wait()
	if len(got) != 2 {
		t.Fatalf("a turn that was not taken stored %+v", got[2:])
	}
}

// TestTuneRunner_EndedAfterTheChatIsFree: the drain's wake finds the child
// gone and its lock free.
func TestTuneRunner_EndedAfterTheChatIsFree(t *testing.T) {
	g := newTuneRunnerRig(t)
	release := g.fifo("hub-started-1")
	ended := 0
	g.r.c.Ended = func() {
		ended++
		if held, err := g.r.Held(5); held || err != nil || g.r.Runs(5, "hub-started-1") {
			t.Errorf("woken with the lock held %v (%v), the child running %v", held, err, g.r.Runs(5, "hub-started-1"))
		}
	}
	if st, err := g.startTaken(5, "hub-started-1", g.now); err != nil || !st.Started {
		t.Fatalf("%+v %v", st, err)
	}
	if !g.r.Runs(5, "hub-started-1") {
		t.Fatal("a living child does not run")
	}
	release()
	g.bg.Wait()
	if ended != 1 {
		t.Fatalf("%d wakes", ended)
	}
}

// TestTuneRunner_StopIsNoFailedStart: the hub's stop ends a taken message's
// child before its start: the message waits for the next hub, uncounted.
func TestTuneRunner_StopIsNoFailedStart(t *testing.T) {
	g := newTuneRunnerRig(t)
	lock, err := g.r.lockPath(5)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	unlock, err := fsutil.LockFile(t.Context(), lock) // the stub waits for it before started
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	forking := make(chan struct{})
	g.r.beforeFork = func() { close(forking) }
	res := make(chan error, 1)
	go func() {
		_, err := g.startTaken(5, "hub-started-1", g.now)
		res <- err
	}()
	<-forking
	g.r.mu.Lock()
	child := g.r.children[tuneKey{conv: 5, turn: "hub-started-1"}]
	g.r.mu.Unlock()
	<-child.forked
	g.r.close()
	if err := <-res; !errors.Is(err, handlers.ErrTuneStopping) {
		t.Fatalf("a start the stop ended: %v", err)
	}
}

// preparing makes the FIFO of a stub in mode prepare; the returned func waits
// until that stub handles SIGTERM, or until gone closes.
func preparing(t *testing.T, dir, turn string) (wait func(gone <-chan struct{})) {
	t.Helper()
	path := filepath.Join(dir, turn+".fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	lines := bufio.NewReader(f)
	return func(gone <-chan struct{}) {
		t.Helper()
		ready := make(chan error, 1)
		go func() { _, err := lines.ReadString('\n'); ready <- err }()
		select {
		case err := <-ready:
			if err != nil {
				t.Fatal(err)
			}
		case <-gone:
			t.Fatal("the child ended before it was ready")
		}
	}
}

// TestTuneRunner_StopWhilePreparingIsNoFailedStart: as the CLI, the child
// answers the stop with an error event; without a stop the same event is the
// message's own failure.
func TestTuneRunner_StopWhilePreparingIsNoFailedStart(t *testing.T) {
	g := newTuneRunnerRig(t)
	for _, stop := range []bool{false, true} {
		turn := fmt.Sprintf("hub-prepare-%v", stop)
		ready := preparing(t, g.dir, turn)
		var st handlers.TuneStart
		var err error
		done := make(chan struct{})
		go func() {
			defer close(done)
			st, err = g.startTaken(5, turn, g.now)
		}()
		ready(done)
		if !stop {
			if found, _, err := g.r.Cancel(5, turn, "phone-A"); !found || err != nil {
				t.Fatal(found, err)
			}
			<-done
			if err != nil || !st.Errored {
				t.Fatalf("a start that failed by itself: %+v %v", st, err)
			}
			g.bg.Wait()
			continue
		}
		g.r.close()
		<-done
		if !errors.Is(err, handlers.ErrTuneStopping) || st != (handlers.TuneStart{}) {
			t.Fatalf("a start the stop ended: %+v %v", st, err)
		}
	}
}

// TestTakenWiring_StopWhilePreparingRunsOnTheNextHub: a message whose child
// the hub's stop ends waits uncounted, and the next hub starts it.
func TestTakenWiring_StopWhilePreparingRunsOnTheNextHub(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(tuneStubDirEnv, dir)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := newChatRigWith(t, policy.MobileAllowed, transport.KindRelay, func(o *Options) {
		o.Tune = &TuneOptions{Exe: exe, Workspace: "zenith", Config: filepath.Join(dir, "config.yaml"), Provider: func() string { return "claude" }}
	})
	target, conv := r.goalChat()
	if _, err := r.d.Exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('target', ?, '2026-12-01T00:00:00Z', 'desktop')`, target); err != nil {
		t.Fatal(err)
	}
	r.linkPhone()
	const turn = "hub-prepare-1"
	ready := preparing(t, dir, turn)
	r.take(conv, turn)
	starts := func(w *wiring) {
		t.Helper()
		t.Cleanup(func() {
			for _, pid := range w.tune.pids() {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
			w.close()
		})
		w.handlers.WakeTakenTurns()
		ended := make(chan struct{})
		go func() { w.handlers.WaitChat(); close(ended) }()
		ready(ended)
	}
	starts(r.w)
	r.w.close()
	got, ok, err := db.TakenTurnByID(t.Context(), r.d, conv, turn)
	if err != nil || !ok || got.Error != "" || got.Attempts != 0 {
		t.Fatalf("after the stop: %+v %v %v", got, ok, err)
	}
	next, err := r.h.buildWiring(r.h.sup.o, r.st, policy.MobileAllowed, actions.NewDispatcher(),
		func(context.Context, actions.Request, actions.Outcome) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	r.h.wiring = next
	starts(next)
}

func TestTuneArgv_TakenMessage(t *testing.T) {
	turn := handlers.TuneTurn{ConversationID: 5, ContextType: db.WatchmanGoalContextType, ContextID: "31", TurnID: "hub-K", Text: "x",
		AttachmentIDs: []int64{4}, SentAt: time.Unix(1_800_000_000, 0)}
	if argv := TuneArgv("", "c", "d", turn, true); slices.Contains(argv, "--taken") {
		t.Fatalf("argv %q", argv)
	}
	turn.TakenAt = time.Unix(1_800_000_060, 0)
	if argv := strings.Join(TuneArgv("", "c", "d", turn, true), " "); !strings.Contains(argv, "--taken") || !strings.Contains(argv, "--attachment 4") {
		t.Fatalf("argv %q", argv)
	}
}

// goalChat is a target and its Watchman goal chat; nothing is handed over.
func (r *chatRig) goalChat() (target, conv int64) {
	r.t.Helper()
	target, err := r.d.CreateTarget(db.Target{Text: "Ship", Level: "day", PeriodStart: "2026-12-10", PeriodEnd: "2026-12-10",
		Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual"})
	if err != nil {
		r.t.Fatal(err)
	}
	tx, err := r.d.Begin()
	if err == nil {
		if conv, err = watchmangoal.ConversationFor(tx, target); err == nil {
			err = tx.Commit()
		}
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return target, conv
}

// take stores a message of the device "phone" as waiting.
func (r *chatRig) take(conv int64, turn string) {
	r.t.Helper()
	if err := chatstore.TakeTurn(r.t.Context(), r.d, db.TakenTurn{TurnID: turn, ConversationID: conv, Device: "phone", Text: "x",
		SentAt: r.now, TakenAt: r.now}, nil, func([]db.TakenTurn) bool { return false }); err != nil {
		r.t.Fatal(err)
	}
}

// linkPhone links the device "phone", whose messages take stores.
func (r *chatRig) linkPhone() {
	r.t.Helper()
	if err := r.st.WithTx(r.t.Context(), func(tx *sql.Tx) error {
		return state.LinkDevice(tx, state.Device{ID: "phone", Name: "phone", Scope: "private", LinkedAt: r.now})
	}); err != nil {
		r.t.Fatal(err)
	}
}

// TestTakenWiring_TickAndChildEndDrain: the hub's timer and a child's end
// both reach the drain.
func TestTakenWiring_TickAndChildEndDrain(t *testing.T) {
	r := newChatRigWith(t, policy.MobileAllowed, transport.KindRelay, func(o *Options) {
		o.Tune = &TuneOptions{Exe: "/opt/hub/watchtower", Workspace: "zenith", Config: "/hub/config.yaml", Provider: func() string { return "claude" }}
	})
	_, conv := r.goalChat()
	returned := func(turn string) bool {
		t.Helper()
		got, ok, err := db.TakenTurnByID(t.Context(), r.d, conv, turn)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		return got.Error != ""
	}
	r.linkPhone()
	// Nothing is handed over, so a drain returns the message.
	r.take(conv, "hub-1")
	r.w.tune.c.Ended()
	r.w.handlers.WaitChat()
	if !returned("hub-1") {
		t.Fatal("a child's end started no drain")
	}
	r.take(conv, "hub-2")
	drain := r.w.chatTimer.drain
	ctx, cancel := context.WithCancel(t.Context())
	r.w.chatTimer.drain = func(ctx context.Context) { drain(ctx); cancel() }
	r.w.chatTimer.run(ctx) // the hub's start, before any tick
	if !returned("hub-2") {
		t.Fatal("the hub's start drained nothing")
	}
}
