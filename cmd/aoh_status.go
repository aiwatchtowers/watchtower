package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/aiconsent"
	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/link"
	"watchtower/internal/claude"
	"watchtower/internal/config"
	"watchtower/internal/hub"
	"watchtower/internal/providers"
)

// The always-on hub's status block (AOH Task 26): the host runner's
// AfterTick builds it from the tick's Snapshot, this host's facts and the
// peer's last report (its applied record), and writes it to the hub dir
// (hub.AOHStatusFileName); its Report is this host's own report, which the
// runner publishes in its applied record for the peer.
//
// Writers: the block file and the report have one writer each, the
// runner's goroutine (AfterTick and Report run on it; one runner per hub
// dir, its flock). The hub reads the file for `hub status` and the
// heartbeat; `aoh status` reads it without the hub.
//
// Failure paths: a stalled-account read that fails keeps the last list
// (logged once per change), so a passing lock does not clear the reason; a
// block write that fails keeps the previous file (atomic rename) and the
// next tick writes again; the hub off or the relay unreachable still
// writes a block (lease unknown, relay_unavailable since the first such
// tick); the runner stopped leaves its last block, which as_of dates. The
// peer's report outlives a record written without one (RequestResend) and
// a restart (the applied record is in the runner's state file).

// aohStatusFacts is this host's facts the block needs beyond the snapshot;
// tests replace them.
type aohStatusFacts struct {
	name func() string
	kind func() string
	// llmRoute is this host's model route; aoh is false on the primary,
	// whose block shows the peer's route (no CLI is asked there).
	llmRoute     func(aoh bool) string
	llmReason    func() string
	backgroundAI func() string
	stalled      func(ctx context.Context) ([]string, error)
	now          func() time.Time
}

// aohStatusInput is one block's input.
type aohStatusInput struct {
	Link    link.State
	Snap    host.Snapshot
	Version string
	// Name, Kind, LLMRoute, LLMReason and BackgroundAI are this host's own.
	Name, Kind, LLMRoute, LLMReason, BackgroundAI string
	Stalled                                       []string
	// RelayDownSince is when this host's relay went unavailable (zero: it
	// is reachable).
	RelayDownSince time.Time
	Now            time.Time
}

// buildAOHStatus is the block and this host's report. The block's reasons
// are the AOH's (UI spec §2.2): on the AOH its own; on the primary the
// AOH's last report while the AOH was heard from within aohPeerFresh, plus
// what only the primary sees (a newer-format peer, its own relay account
// refusing the lease). The primary's own model and relay state are not the
// AOH's and stay out of its block, and so do the accounts the primary
// cannot map (primary_stalled_accounts: signed in on the Mac, not on the
// AOH). relay_unavailable never leaves the host that has it: the report
// leaves it out (a report that reaches the peer went through the relay),
// and an AOH the primary does not hear from shows as Away from
// peer_last_seen.
func buildAOHStatus(in aohStatusInput) (hub.AOHStatus, journal.HostStatus) {
	var local []string
	for _, r := range in.Snap.Status.Reasons {
		switch r {
		case host.ReasonRelayUnreachable:
			local = append(local, hub.AOHReasonRelayUnavailable)
		case host.ReasonNotAdmitted:
			local = append(local, hub.AOHReasonNeedsRelay)
		case host.ReasonClockUnsynced:
			local = append(local, hub.AOHReasonClockUnsynced)
		case host.ReasonFormatMismatch:
			local = append(local, hub.AOHReasonFormatMismatch)
		case host.ReasonRemovedSuspected:
			local = append(local, hub.AOHReasonRemovedSuspected)
		}
	}
	if in.LLMReason != "" {
		local = append(local, in.LLMReason)
	}
	if len(in.Stalled) > 0 {
		local = append(local, hub.AOHReasonAccountUnmapped)
	}
	local = hub.SortAOHReasons(local)
	report := journal.HostStatus{
		Name: in.Name, Kind: in.Kind, Version: in.Version, Reasons: withoutRelayDown(local),
		LLMRoute: in.LLMRoute, BackgroundAI: in.BackgroundAI, Stalled: slices.Clone(in.Stalled),
		LocalOnly: true,
	}

	s := hub.AOHStatus{
		WorkspaceLinkID: in.Link.WorkspaceLinkID,
		Role:            in.Link.Role, Lease: aohLeaseOf(in.Link, in.Snap), Version: in.Version,
		LinkedAt: rfc3339(in.Link.LinkedAt), PeerLastSeen: rfc3339(in.Snap.PeerSeen),
		AsOf: in.Now.UTC().Format(time.RFC3339),
	}
	peer := in.Snap.Peer
	if peer != nil {
		s.PeerName, s.PeerKind, s.PeerVersion = peer.Name, peer.Kind, peer.Version
		s.LLMRoute, s.BackgroundAI = peer.LLMRoute, peer.BackgroundAI
		s.PeerIgnoresLocalOnly = in.Link.Role == link.RolePrimary && !peer.LocalOnly
	}
	if in.Link.Role == link.RoleAOH {
		s.Reasons, s.StalledAccounts = local, slices.Clone(in.Stalled)
		s.LLMRoute, s.BackgroundAI = in.LLMRoute, in.BackgroundAI
		if !in.RelayDownSince.IsZero() && slices.Contains(local, hub.AOHReasonRelayUnavailable) {
			s.RelayUnavailableSince = rfc3339(in.RelayDownSince)
		}
	} else {
		var rs []string
		for _, r := range local {
			if r == hub.AOHReasonFormatMismatch || r == hub.AOHReasonNeedsRelay {
				rs = append(rs, r)
			}
		}
		if peer != nil && !in.Snap.PeerSeen.IsZero() && in.Now.Sub(in.Snap.PeerSeen) <= aohPeerFresh {
			rs = append(rs, withoutRelayDown(peer.Reasons)...)
			s.StalledAccounts = slices.Clone(peer.Stalled)
		}
		s.PrimaryStalledAccounts = slices.Clone(in.Stalled)
		s.Reasons = hub.SortAOHReasons(rs)
	}
	if s.Reasons == nil {
		s.Reasons = []string{}
	}
	if s.StalledAccounts == nil {
		s.StalledAccounts = []string{}
	}
	return s, report
}

// aohPeerFresh is how old the peer's last report the primary still shows
// the reasons of: past it the AOH is Away (UI spec D8), and its old
// reasons say nothing about now.
const aohPeerFresh = 5 * time.Minute

// withoutRelayDown is rs without relay_unavailable (a copy).
func withoutRelayDown(rs []string) []string {
	out := []string{}
	for _, r := range rs {
		if r != hub.AOHReasonRelayUnavailable {
			out = append(out, r)
		}
	}
	return out
}

// aohLeaseOf is the lease as the block shows it: the holder by role, the
// hand-back asked and not yet released.
func aohLeaseOf(st link.State, snap host.Snapshot) hub.AOHLease {
	l := hub.AOHLease{State: hub.AOHLeaseUnknown}
	switch snap.Lease {
	case lease.Held:
		l.State = hub.AOHLeaseHeld
	case lease.HeldByOther:
		l.State = hub.AOHLeaseHeldByOther
	case lease.Free:
		l.State = hub.AOHLeaseFree
	case lease.Unknown:
	}
	if !snap.RecordOK {
		return l
	}
	l.Epoch = snap.Record.Epoch
	if l.State == hub.AOHLeaseHeld || l.State == hub.AOHLeaseHeldByOther {
		switch snap.Record.Holder {
		case st.Primary.HubID:
			l.Holder = hub.AOHHolderPrimary
		case st.AOH.HubID:
			l.Holder = hub.AOHHolderAOH
		}
		l.HandbackRequested = snap.Record.HandbackRequested && !snap.Record.ReleasedForHandback
	}
	return l
}

func rfc3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// aohStatusWriter is the runner's AfterTick and Report (runner goroutine only).
type aohStatusWriter struct {
	dir     string
	link    link.State
	version string
	facts   aohStatusFacts
	logger  *log.Logger

	stalled   []string
	stallErr  string
	relayDown time.Time
	report    *journal.HostStatus
	// writeFailing: the last write failed (its error names a random temp
	// file, so it is logged once until a write succeeds).
	writeFailing bool
}

// afterTick builds and writes the block for one tick.
func (w *aohStatusWriter) afterTick(ctx context.Context, snap host.Snapshot) {
	now := w.facts.now()
	if slices.Contains(snap.Status.Reasons, host.ReasonRelayUnreachable) {
		if w.relayDown.IsZero() {
			w.relayDown = now
		}
	} else {
		w.relayDown = time.Time{}
	}
	if got, err := w.facts.stalled(ctx); err != nil {
		if err.Error() != w.stallErr {
			w.logger.Printf("aoh: reading the stalled accounts failed (the last list kept): %v", err)
		}
		w.stallErr = err.Error()
	} else {
		w.stalled, w.stallErr = got, ""
	}
	s, report := buildAOHStatus(aohStatusInput{
		Link: w.link, Snap: snap, Version: w.version,
		Name: w.facts.name(), Kind: w.facts.kind(), LLMRoute: w.facts.llmRoute(w.link.Role == link.RoleAOH),
		LLMReason: w.facts.llmReason(), BackgroundAI: w.facts.backgroundAI(),
		Stalled: w.stalled, RelayDownSince: w.relayDown, Now: now,
	})
	w.report = &report
	if err := hub.WriteAOHStatus(w.dir, s); err != nil {
		if !w.writeFailing {
			w.logger.Printf("aoh: %v (logged once until a write succeeds)", err)
		}
		w.writeFailing = true
		return
	}
	w.writeFailing = false
}

// reportNow is this host's report for its applied record: the last tick's
// (nil before the first, so the first record carries none).
func (w *aohStatusWriter) reportNow() *journal.HostStatus { return w.report }

// aohDaemonFacts is the daemon's facts for the block. routing is the
// daemon's model providers (primary, fallback "" when off), read once per
// tick by the route probe (the daemon reloads its routing without a
// restart); the tick's reasons are for the same providers as its route.
// routing also gives the daemon's configured claude (the same generation's),
// the one the CLI answer is asked of; ctx is the daemon's, so a stop kills
// an ask in flight.
func aohDaemonFacts(ctx context.Context, database *sql.DB, routing func() (primary, fallback, claudePath string), logger *log.Logger) aohStatusFacts {
	cli := newAOHCLIAuth(ctx, func(ctx context.Context, path string) (string, error) { return aohClaudeAuthAsk(ctx, path) }, time.Now, logger)
	route := &aohRouteProbe{routing: routing, logger: logger, cli: cli}
	return aohStatusFacts{
		name:         aohRelay.Name,
		kind:         func() string { return aohHostKind(runtime.GOOS, os.ReadFile) },
		llmRoute:     route.now,
		llmReason:    route.reason,
		backgroundAI: func() string { return hub.BackgroundAIValue(aiconsent.Current()) },
		stalled:      func(ctx context.Context) ([]string, error) { return accounts.StalledAccounts(ctx, database) },
		now:          time.Now,
	}
}

// aohHostKind is pi on a Raspberry Pi (its device tree says so), mac on
// macOS, server elsewhere.
func aohHostKind(goos string, readFile func(string) ([]byte, error)) string {
	switch goos {
	case "darwin":
		return hub.AOHKindMac
	case "linux":
		if m, err := readFile("/proc/device-tree/model"); err == nil && bytes.Contains(m, []byte("Raspberry Pi")) {
			return hub.AOHKindPi
		}
	}
	return hub.AOHKindServer
}

// aohRouteProbe is the daemon provider's model route (UI spec §2.6), read
// on every tick (a key or a sign-in set in the host's console shows at the
// next tick). A stored key it cannot use is logged once per change.
type aohRouteProbe struct {
	routing func() (primary, fallback, claudePath string)
	logger  *log.Logger
	problem string
	// primary, fallback and claudePath are what the last now read, from
	// one routing; reason uses the providers, so one tick's route and
	// reason never mix two routings.
	primary, fallback, claudePath string
	// cli is the CLI's own answer on how it authenticates, for the
	// provider whose sign-in is never looked at (providers.AuthFromCLI),
	// asked of claudePath's CLI.
	cli *aohCLIAuth
}

// load reads the daemon's providers; an empty primary is the default.
func (p *aohRouteProbe) load() {
	p.primary, p.fallback, p.claudePath = p.routing()
	if p.primary == "" {
		p.primary = config.DefaultAIProvider
	}
}

// reason is the host reason for the providers the tick's route read (the
// writer reads llmRoute first); before any route read, the current ones.
func (p *aohRouteProbe) reason() string {
	if p.primary == "" {
		p.load()
	}
	return providers.LastHostReason(p.primary, p.fallback)
}

func (p *aohRouteProbe) now(aoh bool) string {
	p.load()
	if !aoh {
		return ""
	}
	home, _ := os.UserHomeDir()
	keyDir, err := providers.APIKeyDir()
	if err != nil {
		keyDir = ""
	}
	provider := p.primary
	cliRoute := ""
	if p.cli != nil && providers.AuthFromCLI(provider) {
		cliRoute = p.cli.get(p.claudePath)
	}
	route, problem := aohLLMRoute(provider, keyDir, os.Getenv, home, os.Getenv("CODEX_HOME"), cliRoute)
	key := ""
	if problem != "" {
		key = provider + ": " + problem
	}
	if key != p.problem {
		p.problem = key
		if key != "" {
			p.logger.Printf("aoh: stored %s API key not used: %s", provider, problem)
		}
	}
	return route
}

// aohLLMRoute is provider's route: key when its stored key file loads or
// its key env var is set in the daemon's environment; then plan when its
// CLI's sign-in file is there (codex's auth.json); then cliRoute, the
// CLI's own answer for a provider whose sign-in is not looked at (claude,
// PLANUSAGE-01; with no answer yet, or none the CLI could give, "": not
// known, as the hub contract reads it); none otherwise. "" for a provider
// with neither (a local server: no route to warn about). Another
// provider's key or sign-in does not count, since the daemon's calls do
// not use it. Only provider's key file is read, and no key is kept;
// problem names why that file is skipped.
func aohLLMRoute(provider, keyDir string, getenv func(string) string, home, codexHome, cliRoute string) (route, problem string) {
	envName, ok := providers.APIKeyEnv(provider)
	if !ok {
		return "", ""
	}
	has, problem := providers.HasAPIKey(keyDir, provider)
	if has {
		return hub.AOHLLMRouteKey, ""
	}
	if getenv != nil && strings.TrimSpace(getenv(envName)) != "" {
		// The env key works; a stored file it skipped is still reported.
		return hub.AOHLLMRouteKey, problem
	}
	if signIn := providers.SignInFile(provider, home, codexHome); signIn != "" {
		if fi, err := os.Stat(signIn); err == nil && fi.Mode().IsRegular() && filepath.IsAbs(signIn) {
			return hub.AOHLLMRoutePlan, problem
		}
		return hub.AOHLLMRouteNone, problem
	}
	if providers.AuthFromCLI(provider) {
		switch cliRoute {
		case hub.AOHLLMRouteKey, hub.AOHLLMRoutePlan, hub.AOHLLMRouteNone:
			return cliRoute, problem
		}
		return "", problem
	}
	return hub.AOHLLMRouteNone, problem
}

// aohCLIAuthTTL is how long a CLI's auth answer is used before it is asked
// again; aohCLIAuthTimeout bounds one ask.
const (
	aohCLIAuthTTL     = 5 * time.Minute
	aohCLIAuthTimeout = 15 * time.Second
)

// aohCLIAuth caches a CLI's answer on how it authenticates, for one CLI
// path at a time. get never blocks: a missing or stale answer starts one
// refresh goroutine and the tick uses what is cached ("" before the first
// answer: not known for one tick after a restart). Writers: only the
// refresh goroutine, one at a time (inflight), and get when the path
// changes (it drops the old path's answer; a refresh for the old path
// that ends later is discarded). Reads and writes are under mu. A failed
// ask keeps the last answer and logs its class once per change (a CLI
// that is gone reads none); ctx is the daemon's, so a stop kills the ask's
// process group.
type aohCLIAuth struct {
	ctx      context.Context
	ask      func(ctx context.Context, path string) (string, error)
	now      func() time.Time
	logger   *log.Logger
	mu       sync.Mutex
	path     string
	route    string
	at       time.Time
	inflight bool
	failure  string
	done     chan struct{} // closed after each refresh, for tests
}

func newAOHCLIAuth(ctx context.Context, ask func(context.Context, string) (string, error), now func() time.Time, logger *log.Logger) *aohCLIAuth {
	if ctx == nil {
		ctx = context.Background()
	}
	return &aohCLIAuth{ctx: ctx, ask: ask, now: now, logger: logger}
}

func (c *aohCLIAuth) get(path string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if path != c.path {
		c.path, c.route, c.at = path, "", time.Time{}
	}
	if !c.inflight && (c.at.IsZero() || c.now().Sub(c.at) >= aohCLIAuthTTL) {
		c.inflight = true
		done := make(chan struct{})
		c.done = done
		go c.refresh(path, done)
	}
	return c.route
}

func (c *aohCLIAuth) refresh(path string, done chan struct{}) {
	defer close(done)
	ctx, cancel := context.WithTimeout(c.ctx, aohCLIAuthTimeout)
	defer cancel()
	r, err := c.ask(ctx, path)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inflight = false
	if path != c.path {
		return
	}
	c.at = c.now()
	failure := ""
	switch {
	case err != nil && c.ctx.Err() != nil:
		return // the daemon stops: not a failure of the CLI
	case err == nil:
		c.route = r
	case claude.IsCLIMissing(err):
		c.route = hub.AOHLLMRouteNone
	case errors.Is(err, context.DeadlineExceeded):
		failure = "timeout"
	case errors.Is(err, claude.ErrAuthStatusUnreadable):
		failure = "unreadable answer"
	default:
		failure = errorClass(err)
	}
	if failure != c.failure {
		c.failure = failure
		if failure != "" && c.logger != nil {
			c.logger.Printf("aoh: asking claude for its sign-in state failed (%s); llm_route keeps its last value", failure)
		}
	}
}

// aohClaudeAuthAsk is the CLI ask aohDaemonFacts wires; tests replace it.
var aohClaudeAuthAsk = aohClaudeAuthRoute

// aohClaudeAuthRoute asks claude how it authenticates: the binary and the
// environment the daemon's own claude calls use (claude.FindBinary of the
// configured path; the inherited environment without CLAUDECODE, with
// claude.RichPATH). The stored key the calls also get is not passed: a
// stored key is the key route before the CLI is asked.
//
// The binary and PATH lookups may run a login shell with no deadline of
// their own (read once per process, shared with the daemon's claude
// calls), so the ask waits for them only until ctx ends: a hung shell
// costs one goroutine for the process, never a stuck refresh.
func aohClaudeAuthRoute(ctx context.Context, path string) (string, error) {
	return aohClaudeLookups.ask(ctx, path)
}

// aohClaudeLookup runs claude's lookups off the ask's goroutine: each
// slow first call (a login shell behind its sync.Once) runs once per
// process in its own goroutine, and asks wait for it within ctx.
type aohClaudeLookup struct {
	richPATH  func() string
	find      func(override string) string
	pathOnce  sync.Once
	pathReady chan struct{}
	path      string // RichPATH's answer, set before pathReady closes
	findOnce  sync.Once
	findReady chan struct{}
}

var aohClaudeLookups = newAOHClaudeLookup(claude.RichPATH, claude.FindBinary)

// aohWaitReady waits for ready until ctx ends.
func aohWaitReady(ctx context.Context, ready <-chan struct{}) error {
	select {
	case <-ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func newAOHClaudeLookup(richPATH func() string, find func(string) string) *aohClaudeLookup {
	return &aohClaudeLookup{richPATH: richPATH, find: find, pathReady: make(chan struct{}), findReady: make(chan struct{})}
}

func (l *aohClaudeLookup) ask(ctx context.Context, path string) (string, error) {
	l.pathOnce.Do(func() {
		go func() {
			l.path = l.richPATH()
			close(l.pathReady)
		}()
	})
	if err := aohWaitReady(ctx, l.pathReady); err != nil {
		return "", err
	}
	// A configured claude that is there is used as is (claude.FindBinary's
	// override); only the default discovery may run a login shell.
	bin := path
	if info, err := os.Stat(path); path == "" || err != nil || info.IsDir() {
		l.findOnce.Do(func() {
			go func() {
				l.find("")
				close(l.findReady)
			}()
		})
		if err := aohWaitReady(ctx, l.findReady); err != nil {
			return "", err
		}
		bin = l.find(path)
	}
	env := make([]string, 0, len(os.Environ())+1)
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "CLAUDECODE=") || strings.HasPrefix(e, "PATH=") {
			continue
		}
		env = append(env, e)
	}
	env = append(env, "PATH="+l.path)
	return claude.AuthRoute(ctx, bin, env)
}

// `watchtower aoh status --json`: the block without the hub (UI spec §2,
// "with Mobile sync off").

var aohStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show the always-on host's last status, with or without the hub",
	Long: `Reads the always-on link (aoh.json) and the last status the host runner
wrote, without the hub. as_of is when the runner wrote it: with the hub off
this host does not hear from its peer, so the status can be old.`,
	Args: cobra.NoArgs,
	RunE: runAOHStatus,
}

var aohStatusFlagJSON bool

func init() {
	aohStatusCmd.Flags().BoolVar(&aohStatusFlagJSON, "json", false, "print JSON")
	aohCmd.AddCommand(aohStatusCmd)
}

// aohStatusView is `aoh status`'s output: linked false with no finished
// link; status null when no runner wrote one yet.
type aohStatusView struct {
	Linked bool           `json:"linked"`
	Role   string         `json:"role,omitempty"`
	Status *hub.AOHStatus `json:"status"`
	// Unlinking is a removal under way (Task 35): its recorded step.
	Unlinking *link.Unlinking `json:"unlinking,omitempty"`
	// Removed lists the removed links this host still keeps an entry of.
	Removed []aohRemovedView `json:"removed,omitempty"`
	// HostWarning is localOnlyHostWarning.
	HostWarning string `json:"host_warning,omitempty"`
}

// aohRemovedView is a removed link as `aoh status --json` shows it.
type aohRemovedView struct {
	// WorkspaceLinkID names the removal for `aoh unlink --gone-for-good --link`.
	WorkspaceLinkID string `json:"workspace_link_id"`
	Role            string `json:"role"`
	Name            string `json:"name,omitempty"`
	RemovedAt       string `json:"removed_at"`
	// ZoneDeleteAt is when the primary deletes the zone ("" on the AOH;
	// now once gone-for-good was chosen).
	ZoneDeleteAt string `json:"zone_delete_at,omitempty"`
	GoneForGood  bool   `json:"gone_for_good,omitempty"`
}

func runAOHStatus(cmd *cobra.Command, _ []string) error {
	dir, err := hubDir()
	if err != nil {
		return err
	}
	v, err := readAOHStatusView(dir)
	if err != nil {
		return err
	}
	v.HostWarning = localOnlyHostWarning()
	out := cmd.OutOrStdout()
	if aohStatusFlagJSON {
		return json.NewEncoder(out).Encode(v)
	}
	for _, r := range v.Removed {
		if r.Role == link.RoleAOH {
			_, _ = fmt.Fprintln(out, "This host was removed from the workspace.")
		} else {
			_, _ = fmt.Fprintf(out, "Removed %q at %s; its workspace copy on the relay is deleted at %s.\n", r.Name, r.RemovedAt, r.ZoneDeleteAt)
		}
	}
	if v.Unlinking != nil {
		_, _ = fmt.Fprintf(out, "Removing the always-on link (step %s).\n", v.Unlinking.Step)
	}
	switch {
	case !v.Linked && len(v.Removed) > 0:
	case !v.Linked:
		_, _ = fmt.Fprintln(out, "No always-on link on this host.")
	case v.Status == nil:
		_, _ = fmt.Fprintf(out, "Linked as %s; the host runner has not reported yet.\n", v.Role)
	default:
		s := v.Status
		_, _ = fmt.Fprintf(out, "Linked as %s. As of %s: lease %s (holder %q, epoch %d).\n", v.Role, s.AsOf, s.Lease.State, s.Lease.Holder, s.Lease.Epoch)
		for _, r := range s.Reasons {
			_, _ = fmt.Fprintf(out, "  %s\n", r)
		}
	}
	if v.HostWarning != "" {
		_, _ = fmt.Fprintln(out, v.HostWarning)
	}
	return nil
}

// readAOHStatusView reads dir's link and status block.
func readAOHStatusView(dir string) (aohStatusView, error) {
	es, err := link.LoadRemoved(dir)
	if err != nil {
		return aohStatusView{}, err
	}
	st, ok, err := link.Load(dir)
	if err != nil {
		return aohStatusView{}, err
	}
	linked := ok && st.Linking == ""
	var removed []aohRemovedView
	for _, e := range es {
		if linked && e.Role == link.RoleAOH {
			continue // this host was removed once and linked again since
		}
		r := aohRemovedView{WorkspaceLinkID: e.WorkspaceLinkID, Role: e.Role, Name: e.Name, RemovedAt: rfc3339(e.RemovedAt), GoneForGood: e.GoneForGood}
		if e.ZonePending {
			r.ZoneDeleteAt = rfc3339(e.RemovedAt.Add(link.ZoneRetention))
			if e.GoneForGood {
				r.ZoneDeleteAt = r.RemovedAt
			}
		}
		removed = append(removed, r)
	}
	if !linked {
		return aohStatusView{Removed: removed}, nil
	}
	v := aohStatusView{Linked: true, Role: st.Role, Unlinking: st.Unlinking, Removed: removed}
	s, ok, err := hub.ReadLinkedAOHStatus(dir)
	if err != nil {
		return aohStatusView{}, err
	}
	if ok {
		v.Status = &s
	}
	return v, nil
}
