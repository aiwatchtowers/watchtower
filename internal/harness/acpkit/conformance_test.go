package acpkit

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/ai"
	"watchtower/internal/providers"
)

// TestACPKitConformance takes each scenario of the fake agent through a whole
// life: Start, NewSession, Prompt, Close. The tests beside this one go into
// the details.
func TestACPKitConformance(t *testing.T) {
	const (
		shell = `+call-1:shell:{"command":"touch probe.txt","workdir":"/work"}`
	)
	crashed := func(t *testing.T, err error) {
		wantCategory(t, err, providers.Transport)
		if !errors.Is(err, ErrCrashed) {
			t.Errorf("Prompt = %v, want ErrCrashed", err)
		}
	}
	for _, row := range []struct {
		scenario string
		name     string
		gate     PermissionGate
		cancel   bool // after the first chunk, and the grace is over at once
		chunks   []string
		stop     string // reason
		child    bool   // the agent reports a process of its own group
		usage    string
		update   string
		err      func(*testing.T, error) // nil: none
	}{
		{scenario: "text", chunks: []string{"Hello", " world"}, stop: "end_turn"},
		{
			scenario: "tools", stop: "end_turn",
			chunks: []string{"|", `+call-1:read:{"path":"/work/a.txt"}`, "-call-1:read:true:file text", "Hello"},
		},
		{
			scenario: "permission", name: "permission allowed", gate: gateFunc(allowAll), stop: "end_turn",
			chunks: []string{"|", shell, "-call-1:shell:true:done"},
		},
		{
			scenario: "permission", name: "permission without a gate", stop: "cancelled",
			usage:  `{"inputTokens":3771,"outputTokens":46,"totalTokens":4858,"thoughtTokens":17,"cachedReadTokens":1024}`,
			chunks: []string{"|", shell, "-call-1:shell:false:The user declined this tool call"},
		},
		{
			scenario: "usage", chunks: []string{"Hello"}, stop: "end_turn",
			usage:  `{"inputTokens":355,"outputTokens":10,"totalTokens":5883,"thoughtTokens":26,"cachedReadTokens":5492}`,
			update: `{"sessionUpdate":"usage_update","used":5883,"size":1048576,"cost":{"amount":0,"currency":"USD"}}`,
		},
		{scenario: "crash", chunks: []string{"Hello"}, err: crashed},
		{scenario: "badjson", chunks: []string{"Hello"}, err: crashed},
		{scenario: "hang", chunks: []string{"Hello"}, cancel: true, err: func(t *testing.T, err error) {
			if !errors.Is(err, context.Canceled) || errors.Is(err, ErrCrashed) {
				t.Errorf("Prompt = %v, want the end of ctx", err)
			}
		}},
		{scenario: "grandchild", chunks: []string{"Hello"}, stop: "end_turn", child: true},
	} {
		if row.name == "" {
			row.name = row.scenario
		}
		t.Run(row.name, func(t *testing.T) {
			w := newWatch(t)
			spec := w.spec(row.scenario)
			spec.Gate = row.gate
			c := newConn(spec) // this and run are Start
			kill, signalled := c.signalGroup, 0
			c.signalGroup = func(pid int) {
				signalled = pid
				kill(pid)
			}
			waits := expire(c)
			if err := c.run(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out, end := begin(ctx, session(t, c), script("the scenario brings its own turn"))
			var got []ai.StreamChunk
			for chunk := range out {
				got = append(got, chunk)
				if row.cancel {
					cancel()
					close(<-waits)
					drain(t, waits)
				}
			}
			e := <-end
			wantChunks(t, got, row.chunks...)
			if e.res.StopReason != row.stop || string(e.res.Usage) != row.usage || string(e.res.UsageUpdate) != row.update {
				t.Errorf("Result = %+v", e.res)
			}
			if row.err != nil {
				row.err(t, e.err)
			} else if e.err != nil {
				t.Errorf("Prompt = %v", e.err)
			}

			if row.cancel {
				// The cancel went unheeded and the Conn ends the agent by itself;
				// Close would signal the group too and hide that it did not.
				<-c.done
				if signalled != c.cmd.Process.Pid {
					t.Errorf("before Close the group signalled is %d, want the agent's, %d", signalled, c.cmd.Process.Pid)
				}
			}
			_ = c.Close() // tells of the crash again
			if signalled != c.cmd.Process.Pid {
				t.Errorf("the group signalled is %d, want the agent's, %d", signalled, c.cmd.Process.Pid)
			}
			reported := w.gone()
			if row.child != slices.ContainsFunc(reported, func(line string) bool { return strings.HasPrefix(line, "grandchild ") }) {
				t.Errorf("report = %q, want a grandchild: %v", reported, row.child)
			}
		})
	}
}
