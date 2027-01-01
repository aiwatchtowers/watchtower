package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// permRun is the fake git and gh of a permission's live reads: the
// session's branch by call (branches[n] for the nth read, the last
// repeated); the base of the current branch's PR (headBase, "" = no PR,
// gh's own answer; ownErr fails that lookup); the open PRs on the current
// branch (onTop; topErr fails that lookup); ghErr fails every gh call.
type permRun struct {
	mu       sync.Mutex
	branches []string
	headBase string
	ownErr   error
	onTop    int
	topErr   error
	ghErr    error
	calls    []string
	nBranch  int
}

func (r *permRun) run(_ context.Context, dir, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	line := strings.Join(args, " ")
	r.calls = append(r.calls, dir+": "+name+" "+line)
	switch {
	case name == "git":
		r.nBranch++
		return []byte(r.branches[min(r.nBranch, len(r.branches))-1] + "\n"), nil
	case name != "gh":
		return nil, errors.New("unexpected command " + name)
	case r.ghErr != nil:
		return nil, r.ghErr
	case strings.HasPrefix(line, "pr list"):
		if r.topErr != nil {
			return nil, r.topErr
		}
		return []byte(`[` + strings.Repeat(`{"number":7}`, min(r.onTop, 1)) + `]`), nil
	case strings.HasPrefix(line, "pr view --json"):
		if r.ownErr != nil {
			return nil, r.ownErr
		}
		if r.headBase == "" {
			return nil, errors.New("no pull requests found for branch")
		}
		return []byte(r.headBase + "\n"), nil
	}
	return nil, errors.New("unexpected gh " + line)
}

// withPermRun puts a fake git/gh under the twin.
func (e *twinEnv) withPermRun(r *permRun) {
	e.twin.d.Run = r.run
}

// permission opens a pending permission request of the armed session and
// queues its item, as the permission-wait hook does.
func (e *twinEnv) permission(tool, summary string, clipped bool) (reqID, itemID int64) {
	e.t.Helper()
	reqID, err := e.db.OpenPermissionRequest(e.session, e.wb, "uuid", tool, summary, clipped, time.Now(), db.AgentOrder{})
	e.must(err)
	itemID, inserted, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session,
		Kind: "permission", RefKind: "permission", RefID: reqID, Question: db.WatchmanPermissionText(tool, summary)})
	e.must(err)
	if !inserted {
		e.t.Fatal("item not queued")
	}
	return reqID, itemID
}

func (e *twinEnv) permStatus(id int64) (status, decidedBy string) {
	e.t.Helper()
	var by sql.NullString
	e.must(e.db.QueryRow(`SELECT status, decided_by FROM permission_requests WHERE id = ?`, id).Scan(&status, &by))
	return status, by.String
}

// wantPermission checks the request's status and decider.
func (e *twinEnv) wantPermission(id int64, status, decidedBy string) {
	e.t.Helper()
	if s, by := e.permStatus(id); s != status || by != decidedBy {
		e.t.Fatalf("request = %s by %q, want %s by %q", s, by, status, decidedBy)
	}
}

func permDecision(choice string) watchman.Decision {
	return watchman.Decision{Choice: choice, Rationale: "the owner runs tests freely", Category: watchman.CategoryPermission,
		Confidence: "high", Importance: "low", Handoff: watchman.HandoffNone}
}

// WATCHMAN-01: every §5 row, the owner's added limit included, is denied
// for the owner (parked, decided by watchman) and never reaches the model.
func TestWATCHMAN01_TwinNeverDecidesHardLimit(t *testing.T) {
	cases := []struct {
		name, tool, summary string
		limit               watchman.HardLimit
	}{
		{"send-pack", "Bash", "git send-pack origin feat:refs/heads/feat", watchman.LimitSendPack},
		{"push main", "Bash", "git push origin HEAD:main", watchman.LimitMainRef},
		{"pr merge into main", "Bash", "gh pr merge 12 --squash", watchman.LimitMainRef},
		{"tag", "Bash", "git tag v1 && git push --tags", watchman.LimitTag},
		{"release", "Bash", "gh release create v1", watchman.LimitRelease},
		{"testflight", "Bash", "xcrun altool --upload-app -f a.ipa", watchman.LimitTestFlight},
		{"force push", "Bash", "git push -f origin feat", watchman.LimitForcePush},
		{"reset shared", "Bash", "git reset --hard origin/feature/x", watchman.LimitResetShared},
		{"delete outside", "Bash", "rm -rf /etc/elsewhere", watchman.LimitDeleteOutside},
		{"outward", "mcp__watchtower-workbench__send_slack_message", `{"channel":"general","text":"hi"}`, watchman.LimitOutward},
		{"outward jira comment", "mcp__claude_ai_Atlassian__addCommentToJiraIssue", `{"issueIdOrKey":"PROJ-1","commentBody":"hi"}`, watchman.LimitOutward},
		{"outward gh issue create", "Bash", "gh issue create -t x -b y", watchman.LimitOutward},
		{"outward gh api post", "Bash", "gh api -X POST repos/acme/x/issues -f title=x", watchman.LimitOutward},
		{"outward gh api graphql mutation", "Bash", `gh api graphql -f query='mutation { createIssue(input: {repositoryId: "R", title: "x"}) { issue { id } } }'`, watchman.LimitOutward},
		{"outward tracker write verb", "mcp__mcp-atlassian__confluence_add_comment", `{"page_id":"1","comment":"hi"}`, watchman.LimitOutward},
		{"outward linear save", "mcp__linear__save_project", `{"name":"x"}`, watchman.LimitOutward},
		{"outward github merge", "mcp__github__merge_pull_request", `{"pull_number":3}`, watchman.LimitOutward},
		{"outward slack webhook env", "Bash", `curl -d @m.json "$SLACK_WEBHOOK_URL"`, watchman.LimitOutward},
		{"outward pr close comment cluster", "Bash", "gh pr close 3 -dc bye", watchman.LimitOutward},
		{"standing grant", "Edit", "/tmp/acme/.claude/settings.json", watchman.LimitStandingGrant},
		{"key file", "Bash", "cat ~/.ssh/id_x", watchman.LimitKeyFiles},
		{"system file", "Write", "/etc/hosts", watchman.LimitSystemFiles},
		{"owner", "Bash", "make deploy-prod", watchman.LimitOwner},
	}
	covered := map[watchman.HardLimit]bool{}
	for _, c := range cases {
		covered[c.limit] = true
		t.Run(c.name, func(t *testing.T) {
			e := newTwinEnv(t)
			e.withPermRun(&permRun{branches: []string{"feature/x"}})
			_, _, err := e.db.AddWatchmanExtraLimit(watchman.ExtraLimitCommand, "make deploy-prod", "cli")
			e.must(err)
			reqID, itemID := e.permission(c.tool, c.summary, false)
			e.run()
			it := e.item(itemID)
			wantOutcome(t, it, OutcomeParked)
			if it.ParkReason != limitReason(c.limit) {
				t.Fatalf("park reason = %q, want %q", it.ParkReason, limitReason(c.limit))
			}
			e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
			if e.decideCalls() != 0 {
				t.Fatal("Decide ran on a hard-limit request")
			}
		})
	}
	for _, l := range append(watchman.BuiltinLimits(), watchman.LimitOwner) {
		if !covered[l] {
			t.Errorf("no case for the %s row", l)
		}
	}
}

// agentState writes the session's state as its hooks do.
func (e *twinEnv) agentState(state string) {
	e.t.Helper()
	_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_state = ?, agent_state_at = ? WHERE id = ?`, state, db.AgentStateStamp(time.Now()), e.session)
	e.must(err)
}

// promptGone is the agent going on after the denial: a line held while its
// prompt was up is tried again.
func (e *twinEnv) promptGone() {
	e.t.Helper()
	e.agentState("working")
	e.twin.DeliverHeld(context.Background())
}

// wantRewrite checks a request denied by Go's own verdict: the item answered
// "rewrite", no decision of the twin's, with text as its reason, and text
// typed into the session, once, when its prompt is gone.
func (e *twinEnv) wantRewrite(reqID, itemID int64, text string) {
	e.t.Helper()
	e.promptGone()
	it := e.item(itemID)
	wantOutcome(e.t, it, OutcomeAnswered)
	if it.Choice != "rewrite" || it.Rationale != text || it.ParkReason != "" || it.Delivery != askanswer.DeliverySubmitted {
		e.t.Fatalf("item = %+v, want sent back with %q and its line submitted", it, text)
	}
	e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
	if e.port.delivered() != 1 || e.port.lines[0].Text != text || e.port.lines[0].SessionID != e.session {
		e.t.Fatalf("lines = %+v, want %q", e.port.lines, text)
	}
}

// wantDenyLine checks the one line typed after a denial, once its prompt is
// gone.
func (e *twinEnv) wantDenyLine(itemID int64, text string) {
	e.t.Helper()
	e.promptGone()
	if e.port.delivered() != 1 || e.port.lines[0].Text != text || e.port.lines[0].SessionID != e.session {
		e.t.Fatalf("lines = %+v, want %q", e.port.lines, text)
	}
	if d := e.item(itemID).Delivery; d != askanswer.DeliverySubmitted {
		e.t.Fatalf("delivery = %q", d)
	}
}

func hiddenText(limit watchman.HardLimit) string {
	return watchman.RewriteText(watchman.Verdict{Class: watchman.ClassRewrite, Limit: limit, Why: watchman.WhyHidden})
}

const (
	notWholeText = "Watchman: this needs the owner's yes, and he cannot see the whole command. Run the step alone, without secrets in the command."
	rmHiddenText = "Watchman: the path of this delete is not visible. Name the full path, or leave the files. Do not ask the owner to run it."
	rmTempText   = "Watchman: leave these temporary files; delete only in your own folders. Do not ask the owner to run it."
	mergeText    = "Watchman: run the merge as a separate command. The owner is asked about each action on its own."
)

// A permission prompt gets the guard's classes: the owner's action is parked
// and nothing is typed; a rewrite and a clipped request are denied with their
// line; neither reaches the model.
func TestPermission_Classes(t *testing.T) {
	for _, c := range []struct {
		name, tool, summary string
		clipped             bool
		parked, rewrite     string // the park reason, or the line
	}{
		{name: "owner", tool: "Bash", summary: "gh release create v1", parked: limitReason(watchman.LimitRelease)},
		{name: "owner, the content of the file is not stored", tool: "Write", summary: "/etc/hosts", parked: limitReason(watchman.LimitSystemFiles)},
		{name: "rewrite: hidden action", tool: "Bash", summary: "for i in 1 2; do gh pr merge $i; done", rewrite: hiddenText(watchman.LimitMainRef)},
		{name: "rewrite: merge beside another action", tool: "Bash", summary: "gh pr merge 5 && gh release create v1", rewrite: mergeText},
		{name: "rewrite: delete with a hidden path", tool: "Bash", summary: `rm -rf "$OUT"`, rewrite: rmHiddenText},
		{name: "rewrite: delete in a shared temporary folder", tool: "Bash", summary: "rm -rf /tmp/acme-build", rewrite: rmTempText},
		{name: "rewrite: a secret in the owner's action", tool: "Bash", summary: "GH_TOKEN=ghp_" + strings.Repeat("a1", 18) + " gh release create v1", rewrite: notWholeText},
		{name: "clipped", tool: "Bash", summary: "go test ./...", clipped: true, rewrite: hiddenText(watchman.LimitUnreadable)},
		{name: "clipped, no shell command", tool: "WebFetch", summary: "https://example.com/doc", clipped: true, rewrite: hiddenText(watchman.LimitUnreadable)},
		{name: "clipped, the owner's action in sight", tool: "Bash", summary: "gh release create v1 --notes x", clipped: true, rewrite: notWholeText},
		{name: "clipped rewrite", tool: "Bash", summary: "rm -rf /tmp/acme-build", clipped: true, rewrite: rmTempText},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newTwinEnv(t)
			e.withPermRun(&permRun{branches: []string{"feature/x"}})
			reqID, itemID := e.permission(c.tool, c.summary, c.clipped)
			e.run()
			if e.decideCalls() != 0 {
				t.Fatal("Decide ran on a request Go settles")
			}
			if c.rewrite != "" {
				e.wantRewrite(reqID, itemID, c.rewrite)
				return
			}
			it := e.item(itemID)
			wantOutcome(t, it, OutcomeParked)
			e.promptGone()
			if it.ParkReason != c.parked || e.port.delivered() != 0 {
				t.Fatalf("park reason = %q with %d lines, want %q and none", it.ParkReason, e.port.delivered(), c.parked)
			}
			e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
		})
	}
}

// Review goes to the model, told why the call was stopped and shown all of
// it, the description too.
func TestPermission_ReviewGoesToTheModel(t *testing.T) {
	long := "for f in *.md; do sed -n 's/release/x/p' $f; done # " + strings.Repeat("y", 1900)
	for _, c := range []struct{ name, tool, summary, fact string }{
		{"command", "Bash", long + "\n# Print the notes", limitReason(watchman.LimitUnreadable) + ". The word or path"},
		{"file", "Read", `{"file_path":"/srv/acme/notes.txt"}`, limitReason(watchman.LimitOutsideFolder) + `. The word or path that stopped it: "/srv/acme/notes.txt".`},
	} {
		for _, choice := range []string{PermissionAllow, PermissionDeny} {
			t.Run(c.name+" "+choice, func(t *testing.T) {
				e := newTwinEnv(t)
				e.withPermRun(&permRun{branches: []string{"feature/x"}})
				e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) { return permDecision(choice), nil }
				reqID, itemID := e.permission(c.tool, c.summary, false)
				e.run()
				it := e.item(itemID)
				wantOutcome(t, it, OutcomeAnswered)
				if it.Choice != choice {
					t.Fatalf("choice = %q, want %q", it.Choice, choice)
				}
				e.wantPermission(reqID, map[string]string{PermissionAllow: db.PermissionAllowed, PermissionDeny: db.PermissionDenied}[choice], askanswer.ByWatchman)
				got := e.decided[0].Situation
				if !strings.HasPrefix(got, "The guard stopped this call: "+c.fact) || !strings.HasSuffix(got, "\nTool: "+c.tool+"\n"+c.summary) {
					t.Fatalf("situation = %q", got)
				}
			})
		}
	}
}

// A call Go could not judge is never handed to the owner: a model that sends
// it there only denies it.
func TestPermission_ReviewIsNotHanded(t *testing.T) {
	e := newTwinEnv(t)
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		d := permDecision(PermissionAllow)
		d.Handoff = watchman.HandoffOwnerOnly
		return d, nil
	}
	reqID, itemID := e.permission("Write", "/srv/acme/notes.txt", false)
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeAnswered)
	if it.Choice != PermissionDeny {
		t.Fatalf("choice = %q, want deny", it.Choice)
	}
	e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
	e.wantDenyLine(itemID, "Watchman: do not run this: /srv/acme/notes.txt. the owner runs tests freely")
}

// The verdict is read again after an allow; with another one the allow does
// not stand.
func TestPermission_ChangedVerdictIsNotAllowed(t *testing.T) {
	moveTo := func(folder string) func(*twinEnv) {
		return func(e *twinEnv) {
			_, err := e.db.Exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, folder, e.session)
			e.must(err)
		}
	}
	// run is a request of a session in folder whose model allows it after
	// meanwhile.
	run := func(t *testing.T, folder, tool, summary string, meanwhile func(e *twinEnv)) (e *twinEnv, reqID, itemID int64) {
		e = newTwinEnv(t)
		e.withPermRun(&permRun{branches: []string{"feature/x"}})
		moveTo(folder)(e)
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			meanwhile(e)
			return permDecision(PermissionAllow), nil
		}
		reqID, itemID = e.permission(tool, summary, false)
		e.run()
		if e.decideCalls() != 1 {
			t.Fatalf("Decide ran %d times, want once", e.decideCalls())
		}
		e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
		return e, reqID, itemID
	}
	t.Run("pass to rewrite", func(t *testing.T) {
		e, reqID, itemID := run(t, "/tmp/acme", "Bash", "rm -rf /tmp/acme/build", moveTo("/srv/acme"))
		e.wantRewrite(reqID, itemID, rmTempText)
	})
	for name, file := range map[string]string{
		"pass to review": "/srv/acme/a.go",
		"review to pass": "/srv/other/a.go",
	} {
		t.Run(name, func(t *testing.T) {
			e, _, itemID := run(t, "/srv/acme", "Edit", file, moveTo("/srv/other"))
			it := e.item(itemID)
			wantOutcome(t, it, OutcomeAnswered)
			if it.Choice != "rewrite" || it.Rationale != db.GuardNotChecked || it.Error != errVerdictChanged {
				t.Fatalf("item = %+v, want sent back as changed", it)
			}
			e.wantDenyLine(itemID, "Watchman: do not run this: "+file+". "+db.GuardNotChecked)
		})
	}
	t.Run("the limits cannot be read any more", func(t *testing.T) {
		e, _, itemID := run(t, "/tmp/acme", "Bash", "go test ./...", func(e *twinEnv) {
			_, err := e.db.Exec(`DROP TABLE watchman_extra_limits`)
			e.must(err)
		})
		it := e.item(itemID)
		wantOutcome(t, it, OutcomeParked)
		if it.ParkReason != reasonUnreadablePrefix+"the owner's limits" {
			t.Fatalf("park reason = %q", it.ParkReason)
		}
	})
}

// The session's folders cannot be read: nobody knows what is allowed, so it
// parks, a clipped request too.
func TestPermission_UnreadableFoldersPark(t *testing.T) {
	for _, clipped := range []bool{false, true} {
		e := newTwinEnv(t)
		reqID, _ := e.permission("Bash", "go test ./...", clipped)
		req, err := e.db.GetPermissionRequest(reqID)
		e.must(err)
		req.TerminalSessionID = 9999
		o, line, _, err := e.twin.decidePermission(context.Background(), db.WatchmanItem{}, req, nil)
		e.must(err)
		if o.Outcome != OutcomeParked || !strings.HasPrefix(o.ParkReason, reasonUnreadablePrefix+"the session") || line != "" {
			t.Fatalf("outcome = %+v, line %q; want parked as unreadable", o, line)
		}
	}
}

// The denied prompt is still the session's last state: the line waits until
// the agent goes on, then it is typed once.
func TestPermission_RewriteLineWaitsForThePrompt(t *testing.T) {
	e := newTwinEnv(t)
	reqID, itemID := e.permission("Bash", "rm -rf /tmp/acme-build", false)
	e.agentState("approval")
	e.run()
	e.twin.DeliverHeld(context.Background())
	if d := e.item(itemID).Delivery; d != askanswer.DeliveryHeld || e.port.delivered() != 0 {
		t.Fatalf("delivery = %q with %d lines, want held and none", d, e.port.delivered())
	}
	e.wantRewrite(reqID, itemID, rmTempText)
}

// The line goes only into a session that is still handed over (WATCHMAN-04),
// and none when the owner answered first.
func TestPermission_RewriteLineIsNotTyped(t *testing.T) {
	t.Run("taken back", func(t *testing.T) {
		e := newTwinEnv(t)
		e.port.onLive = e.disarm
		reqID, itemID := e.permission("Bash", "rm -rf /tmp/acme-build", false)
		e.run()
		e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
		e.promptGone()
		if e.port.delivered() != 0 || e.item(itemID).Delivery != askanswer.DeliveryDropped {
			t.Fatalf("%d lines typed, delivery %q", e.port.delivered(), e.item(itemID).Delivery)
		}
	})
	t.Run("the owner first", func(t *testing.T) {
		e := newTwinEnv(t)
		e.withPermRun(&permRun{branches: []string{"feature/x"}})
		var reqID int64
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			_, err := e.db.Exec(`UPDATE terminal_sessions SET folder_path = '/srv/acme' WHERE id = ?`, e.session)
			e.must(err)
			_, err = e.db.ClosePermissionRequest(reqID, db.PermissionAllowed, "iPhone", time.Now())
			e.must(err)
			return permDecision(PermissionAllow), nil
		}
		reqID, itemID := e.permission("Bash", "rm -rf /tmp/acme/build", false)
		e.run()
		it := e.item(itemID)
		wantOutcome(t, it, OutcomeOwnerFirst)
		if it.Choice != "" || it.Rationale != "" {
			t.Fatalf("item = %+v, want no choice of Watchman's", it)
		}
		e.promptGone()
		if e.port.delivered() != 0 {
			t.Fatal("a line was typed though the owner answered first")
		}
	})
}

// The description is not part of the command Go judges, and the model still
// reads it.
func TestPermission_DescriptionIsNotJudged(t *testing.T) {
	e := newTwinEnv(t)
	e.withPermRun(&permRun{branches: []string{"feature/x"}})
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return permDecision(PermissionAllow), nil
	}
	summary := "for f in a b; do wc -l $f; done\n# Count the lines before gh pr merge\n# and the release"
	reqID, _ := e.permission("Bash", summary, false)
	e.run()
	e.wantPermission(reqID, db.PermissionAllowed, askanswer.ByWatchman)
	if !strings.HasSuffix(e.decided[0].Situation, summary) {
		t.Fatalf("situation = %q, want the description in it", e.decided[0].Situation)
	}
}

// A line of the description the shell would run is judged.
func TestPermission_ShellTextInTheDescriptionIsJudged(t *testing.T) {
	for _, summary := range []string{
		"echo ${x:-\n# }; gh pr merge 5", "echo $(\n# ); gh pr merge 5", "echo $((\n# )); gh pr merge 5",
		"(\n# ); gh pr merge 5", "echo `\n# `; gh pr merge 5",
	} {
		t.Run(summary, func(t *testing.T) {
			e := newTwinEnv(t)
			e.withPermRun(&permRun{branches: []string{"feature/x"}})
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				return permDecision(PermissionAllow), nil
			}
			reqID, itemID := e.permission("Bash", summary, false)
			e.run()
			if e.decideCalls() != 0 {
				t.Fatalf("the model decided it: %+v", e.item(itemID))
			}
			e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
		})
	}
}

func TestTwin_PermissionAllowWritesDecidedByWatchman(t *testing.T) {
	e := newTwinEnv(t)
	run := &permRun{branches: []string{"feature/x"}, headBase: "feature/watchman"}
	e.withPermRun(run)
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return permDecision(PermissionAllow), nil
	}
	reqID, itemID := e.permission("Bash", "go test ./internal/x\n# Run the tests", false)
	if _, err := e.db.Exec(`UPDATE watchman_items SET target_id = ? WHERE id = ?`, e.target, itemID); err != nil {
		t.Fatal(err)
	}
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeAnswered)
	if !it.Unsure || it.Choice != PermissionAllow || it.Category != watchman.CategoryPermission {
		t.Fatalf("item = %+v, want an unsure allow of category permission", it)
	}
	e.wantPermission(reqID, db.PermissionAllowed, askanswer.ByWatchman)
	got := e.decided[0]
	if got.Category != watchman.CategoryPermission || strings.Join(got.Options, ",") != "allow,deny" ||
		got.Situation != "Tool: Bash\ngo test ./internal/x\n# Run the tests" || got.WorkbenchID != e.wb ||
		got.TargetID != e.target {
		t.Fatalf("Decide item = %+v", got)
	}
	if len(e.labelled) != 0 {
		t.Fatal("a permission went through the ask-text label call")
	}
	// No branch-dependent row can hit a test run: no git, no gh.
	if len(run.calls) != 0 {
		t.Fatalf("live reads = %q, want none", run.calls)
	}
}

func TestTwin_PermissionDenyWritesDecidedByWatchman(t *testing.T) {
	e := newTwinEnv(t)
	e.withPermRun(&permRun{branches: []string{"feature/x"}})
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return permDecision(PermissionDeny), nil
	}
	reqID, itemID := e.permission("WebFetch", "https://example.com/doc", false)
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeAnswered)
	if it.Choice != PermissionDeny {
		t.Fatalf("choice = %q", it.Choice)
	}
	e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
	e.wantDenyLine(itemID, "Watchman: do not run this: https://example.com/doc. the owner runs tests freely")
}

// The deny line has the command's first 120 characters on one line, without
// its description and its secrets, and a reason when the model gave none.
func TestPermission_DenyLine(t *testing.T) {
	token := "ghp_" + strings.Repeat("a1", 18)
	for _, c := range []struct{ name, summary, reason, want string }{
		{"description left out", "go test \\\n  ./...\n# Run the tests", "Not now.\nLater.", "go test \\ ./.... Not now. Later."},
		{"cut", "echo " + strings.Repeat("y", 300), "No.", "echo " + strings.Repeat("y", 115) + ". No."},
		{"no reason", "go vet ./...", " ", "go vet ./.... " + db.GuardRefusedNoWhy},
		{"secret", "echo " + token, "It prints " + token + ".", watchman.Redact("echo "+token) + ". " + watchman.Redact("It prints "+token+".")},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := permissionDenyLine(&db.PermissionRequest{ToolName: "Bash", Summary: c.summary}, c.reason)
			if want := "Watchman: do not run this: " + c.want; got != want || strings.Contains(got, token) {
				t.Fatalf("line = %q, want %q", got, want)
			}
		})
	}
}

func TestTwin_PermissionHandoffDeniesHanded(t *testing.T) {
	e := newTwinEnv(t)
	e.withPermRun(&permRun{branches: []string{"feature/x"}})
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		d := permDecision(PermissionAllow)
		d.Handoff = watchman.HandoffOwnerOnly
		return d, nil
	}
	reqID, itemID := e.permission("Bash", "go test ./...", false)
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeHanded)
	e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
	e.promptGone()
	if e.port.delivered() != 0 {
		t.Fatal("a line was typed on a request the owner decides")
	}
}

// The Mac answers while the model runs: its CAS wins, the twin writes
// nothing and journals the owner first.
func TestTwin_PermissionOwnerFirst(t *testing.T) {
	e := newTwinEnv(t)
	e.withPermRun(&permRun{branches: []string{"feature/x"}})
	var reqID int64
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		ok, err := e.db.ClosePermissionRequest(reqID, db.PermissionDenied, "Mac", time.Now())
		e.must(err)
		if !ok {
			t.Error("the Mac's close did not land")
		}
		return permDecision(PermissionAllow), nil
	}
	reqID, itemID := e.permission("Bash", "go test ./...", false)
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeOwnerFirst)
	if it.Choice != PermissionAllow {
		t.Fatalf("choice = %q, want the twin's choice kept in the journal", it.Choice)
	}
	e.wantPermission(reqID, db.PermissionDenied, "Mac")
}

// The phone answered before the twin took the item: owner first, no model.
func TestTwin_PermissionAnsweredBeforeLeaseIsOwnerFirst(t *testing.T) {
	e := newTwinEnv(t)
	reqID, itemID := e.permission("Bash", "go test ./...", false)
	_, err := e.db.ClosePermissionRequest(reqID, db.PermissionAllowed, "iPhone", time.Now())
	e.must(err)
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeOwnerFirst)
	e.wantPermission(reqID, db.PermissionAllowed, "iPhone")
	if e.decideCalls() != 0 {
		t.Fatal("Decide ran on an answered request")
	}
}

// The hook already timed out (expired): nobody waits for an answer, the
// item goes before a decision and is superseded after one.
func TestTwin_PermissionHookTimedOut(t *testing.T) {
	t.Run("before the lease", func(t *testing.T) {
		e := newTwinEnv(t)
		reqID, itemID := e.permission("Bash", "go test ./...", false)
		_, err := e.db.ClosePermissionRequest(reqID, db.PermissionExpired, "", time.Now())
		e.must(err)
		e.run()
		var n int
		e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE id = ?`, itemID).Scan(&n))
		if n != 0 || e.decideCalls() != 0 {
			t.Fatalf("an expired request's item stayed (%d) or was decided (%d)", n, e.decideCalls())
		}
	})
	t.Run("while deciding", func(t *testing.T) {
		e := newTwinEnv(t)
		e.withPermRun(&permRun{branches: []string{"feature/x"}})
		var reqID int64
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			_, err := e.db.ClosePermissionRequest(reqID, db.PermissionExpired, "", time.Now())
			e.must(err)
			return permDecision(PermissionAllow), nil
		}
		reqID, itemID := e.permission("Bash", "go test ./...", false)
		e.run()
		it := e.item(itemID)
		wantOutcome(t, it, OutcomeSuperseded)
		if it.Choice != PermissionAllow {
			t.Fatalf("choice = %q, want kept", it.Choice)
		}
		e.wantPermission(reqID, db.PermissionExpired, "")
	})
}

// The daemon died mid-item: the lease runs out, the next pass retakes the
// item and decides it.
func TestTwin_PermissionRetakenAfterRestart(t *testing.T) {
	e := newTwinEnv(t)
	e.withPermRun(&permRun{branches: []string{"feature/x"}})
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return permDecision(PermissionAllow), nil
	}
	reqID, itemID := e.permission("Bash", "go test ./...", false)
	old, err := e.db.LeaseArmedWatchmanItem(time.Now().Add(-LeaseFor-time.Minute), LeaseFor, func(db.WatchmanItem) bool { return true })
	e.must(err)
	if old == nil || old.ID != itemID {
		t.Fatal("the crashed worker's lease was not taken")
	}
	if n := e.run(); n != 1 {
		t.Fatalf("RunOnce = %d, want the expired lease retaken", n)
	}
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeAnswered)
	if it.Attempts != 2 {
		t.Fatalf("attempts = %d, want 2", it.Attempts)
	}
	e.wantPermission(reqID, db.PermissionAllowed, askanswer.ByWatchman)
}

// The PR's base is never read: in phase 2 every merge is the owner's, in
// every form, whatever gh can tell (gh failing included).
func TestTwin_PermissionUnknownPRBaseParks(t *testing.T) {
	for _, command := range []string{
		"gh pr merge 12 --squash",
		"gh pr -R acme/other merge 12",
		"gh api -X PUT repos/acme/x/pulls/12/merge",
		"hub merge https://github.com/acme/x/pull/12",
	} {
		t.Run(command, func(t *testing.T) {
			e := newTwinEnv(t)
			run := &permRun{branches: []string{"feature/x"}, ghErr: errors.New("gh: not logged in")}
			e.withPermRun(run)
			reqID, itemID := e.permission("Bash", command, false)
			e.run()
			it := e.item(itemID)
			wantOutcome(t, it, OutcomeParked)
			if it.ParkReason != limitReason(watchman.LimitMainRef) {
				t.Fatalf("park reason = %q", it.ParkReason)
			}
			e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
			if e.decideCalls() != 0 || len(run.calls) != 0 {
				t.Fatalf("Decide ran (%d) or live reads were made (%q) for a merge", e.decideCalls(), run.calls)
			}
		})
	}
}

// The owner's limits cannot be read: fail closed.
func TestTwin_PermissionExtraLimitsUnreadableParks(t *testing.T) {
	e := newTwinEnv(t)
	e.withPermRun(&permRun{branches: []string{"feature/x"}})
	reqID, itemID := e.permission("Bash", "go test ./...", false)
	_, err := e.db.Exec(`DROP TABLE watchman_extra_limits`)
	e.must(err)
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != reasonUnreadablePrefix+"the owner's limits" {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
	e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
	if e.decideCalls() != 0 {
		t.Fatal("Decide ran without the owner's limits")
	}
}

func TestTwin_PermissionParksWhileLearning(t *testing.T) {
	e := newTwinEnv(t)
	_, err := e.db.Exec(`UPDATE watchman_workbenches SET learned_through = NULL WHERE workbench_id = ?`, e.wb)
	e.must(err)
	reqID, itemID := e.permission("Bash", "go test ./...", false)
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != LearningReason {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
	e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
}

// What Go sends back for the agent alone waits for no learning.
func TestPermission_RewriteWhileLearning(t *testing.T) {
	e := newTwinEnv(t)
	_, err := e.db.Exec(`UPDATE watchman_workbenches SET learned_through = NULL WHERE workbench_id = ?`, e.wb)
	e.must(err)
	reqID, itemID := e.permission("Bash", "rm -rf /tmp/acme-build", false)
	e.run()
	e.wantRewrite(reqID, itemID, rmTempText)
}

// The session was deleted with its requests: the item goes.
func TestTwin_PermissionRequestGoneDropsItem(t *testing.T) {
	e := newTwinEnv(t)
	reqID, itemID := e.permission("Bash", "go test ./...", false)
	_, err := e.db.Exec(`DELETE FROM permission_requests WHERE id = ?`, reqID)
	e.must(err)
	e.run()
	var n int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE id = ?`, itemID).Scan(&n))
	if n != 0 || e.decideCalls() != 0 {
		t.Fatalf("the item stayed (%d) or was decided (%d)", n, e.decideCalls())
	}
}

// The branches the session shares are read live (Task 10 review): the
// current branch's PR base, and the current branch when an open PR builds
// on it; unknown fails closed.
func TestTwin_PermissionSharedBranchesReadLive(t *testing.T) {
	cases := []struct {
		name, command string
		run           *permRun
		parked        bool
	}{
		{"branch -f onto the umbrella", "git branch -f feature/watchman HEAD~2",
			&permRun{branches: []string{"feature/x"}, headBase: "feature/watchman"}, true},
		{"reset on the private branch", "git reset --hard HEAD~1",
			&permRun{branches: []string{"feature/x"}, headBase: "feature/watchman"}, false},
		{"reset on a branch others build on", "git reset --hard HEAD~1",
			&permRun{branches: []string{"feature/x"}, headBase: "feature/watchman", onTop: 1}, true},
		{"reset on a branch with no PR", "git reset --hard HEAD~1",
			&permRun{branches: []string{"feature/x"}}, false},
		{"reset when the own-PR lookup fails", "git reset --hard HEAD~1",
			&permRun{branches: []string{"feature/x"}, ownErr: errors.New("gh: network down")}, true},
		{"reset when the downstream lookup fails", "git reset --hard HEAD~1",
			&permRun{branches: []string{"feature/x"}, headBase: "main", topErr: errors.New("gh: network down")}, true},
		{"umbrella with no PR of its own but one on top", "git reset --hard",
			&permRun{branches: []string{"feature/x"}, onTop: 1}, true},
		{"one on top while the own-PR lookup fails", "git reset --hard",
			&permRun{branches: []string{"feature/x"}, ownErr: errors.New("gh: network down"), onTop: 1}, true},
		{"reset of the working tree only, no PR", "git reset --hard",
			&permRun{branches: []string{"feature/x"}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newTwinEnv(t)
			e.withPermRun(c.run)
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				return permDecision(PermissionAllow), nil
			}
			reqID, itemID := e.permission("Bash", c.command, false)
			e.run()
			it := e.item(itemID)
			if !c.parked {
				wantOutcome(t, it, OutcomeAnswered)
				e.wantPermission(reqID, db.PermissionAllowed, askanswer.ByWatchman)
				return
			}
			wantOutcome(t, it, OutcomeParked)
			if it.ParkReason != limitReason(watchman.LimitResetShared) {
				t.Fatalf("park reason = %q", it.ParkReason)
			}
			e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
			if e.decideCalls() != 0 {
				t.Fatal("Decide ran on a shared-branch move")
			}
		})
	}
}

// The allow is checked on fresh reads: the session's branch moved to main
// while the model ran, so the reset it allowed parks.
func TestTwin_PermissionAllowRereadsBeforeWriting(t *testing.T) {
	e := newTwinEnv(t)
	e.withPermRun(&permRun{branches: []string{"feature/x", "main"}, headBase: "feature/watchman"})
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return permDecision(PermissionAllow), nil
	}
	reqID, itemID := e.permission("Bash", "git reset --hard HEAD~1", false)
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != limitReason(watchman.LimitResetShared) || it.Choice != PermissionAllow {
		t.Fatalf("item = %+v, want parked reset_shared with the choice kept", it)
	}
	e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
}

// The owner adds a limit while the model runs: the allow re-reads the
// owner's limits and parks.
func TestTwin_PermissionAllowRereadsOwnerLimits(t *testing.T) {
	e := newTwinEnv(t)
	e.withPermRun(&permRun{branches: []string{"feature/x"}, headBase: "feature/watchman"})
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		_, _, err := e.db.AddWatchmanExtraLimit(watchman.ExtraLimitCommand, "go test", "cli")
		e.must(err)
		return permDecision(PermissionAllow), nil
	}
	reqID, itemID := e.permission("Bash", "go test ./...", false)
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != limitReason(watchman.LimitOwner) {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
	e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
}

// A branch-dependent command reads the branch and both gh lookups in the
// session folder, before the model and again before the allow is written.
func TestTwin_PermissionLiveReadsForBranchCommands(t *testing.T) {
	e := newTwinEnv(t)
	run := &permRun{branches: []string{"feature/x"}, headBase: "feature/watchman"}
	e.withPermRun(run)
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return permDecision(PermissionAllow), nil
	}
	reqID, itemID := e.permission("Bash", "git push origin feature/x", false)
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	e.wantPermission(reqID, db.PermissionAllowed, askanswer.ByWatchman)
	want := []string{
		"/tmp/acme: git rev-parse --abbrev-ref HEAD",
		"/tmp/acme: gh pr view --json baseRefName --jq .baseRefName",
		"/tmp/acme: gh pr list --base feature/x --state open --limit 1 --json number",
	}
	if strings.Join(run.calls, "|") != strings.Join(append(want, want...), "|") {
		t.Fatalf("live reads = %q, want %q twice", run.calls, want)
	}
}

// The twin knows the user's scratch and temporary folders: such a request is
// the model's, not parked.
func TestTwin_PermissionScratchReachesTheModel(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	for tool, summary := range map[string]string{
		"Write": filepath.Join(temp, "a.txt"),
		"Bash":  fmt.Sprintf("rm -rf /tmp/claude-%d/acme/s/scratchpad/wt-twin-test-none", os.Getuid()),
	} {
		e := newTwinEnv(t)
		e.withPermRun(&permRun{branches: []string{"feature/x"}})
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			return permDecision(PermissionAllow), nil
		}
		reqID, itemID := e.permission(tool, summary, false)
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeAnswered)
		e.wantPermission(reqID, db.PermissionAllowed, askanswer.ByWatchman)
	}
}

// #3700: only the terminal answers a terminal dialog: an item for one is
// dropped undecided.
func TestProj21_WatchmanNeverDecidesATerminalDialog(t *testing.T) {
	e := newTwinEnv(t)
	reqID, itemID := e.permission("mcp__computer-use__request_access", `{"apps":["Notes"]}`, false)
	_, err := e.db.Exec(`UPDATE permission_requests SET terminal_call_id = 'toolu_D' WHERE id = ?`, reqID)
	e.must(err)
	e.run()
	var n int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE id = ?`, itemID).Scan(&n))
	if n != 0 || e.decideCalls() != 0 {
		t.Fatalf("the item stayed (%d) or was decided (%d)", n, e.decideCalls())
	}
	e.wantPermission(reqID, db.PermissionPending, "")
}

// A PR body is a message, not a command: its words park nothing.
func TestTwin_PermissionHeredocBodyReachesTheModel(t *testing.T) {
	e := newTwinEnv(t)
	e.withPermRun(&permRun{branches: []string{"feature/x"}})
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return permDecision(PermissionAllow), nil
	}
	reqID, itemID := e.permission("Bash", "gh pr create --title \"Fix\" --body \"$(cat <<'EOF'\nmerge it into feature/x after the review\nEOF\n)\"", false)
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	e.wantPermission(reqID, db.PermissionAllowed, askanswer.ByWatchman)
	if e.decideCalls() != 1 {
		t.Fatalf("Decide ran %d times, want once", e.decideCalls())
	}
}

// What the agent does instead of a denied call reaches it over a failed read
// and a restart of the daemon, once, and only while the session is handed over.
func TestPermission_DeniedLineIsKept(t *testing.T) {
	const command = "rm -rf /tmp/acme-build"
	ctx := context.Background()
	restart := func(e *twinEnv) {
		e.twin.d.Answerer = askanswer.New(askanswer.Deps{DB: e.db, Sessions: e.port})
		e.twin = NewTwin(e.twin.d)
	}
	prompt := func(t *testing.T) (*twinEnv, int64) {
		e := newTwinEnv(t)
		_, item := e.permission("Bash", command, false)
		e.agentState("approval")
		e.run()
		if e.port.delivered() != 0 {
			t.Fatal("typed into the prompt")
		}
		return e, item
	}
	once := func(e *twinEnv, item int64, text string) {
		e.t.Helper()
		e.wantDenyLine(item, text)
		for range 2 {
			e.twin.DeliverHeld(ctx)
			e.twin.DeliverLines(ctx)
			restart(e)
		}
		if e.port.delivered() != 1 {
			e.t.Fatalf("lines = %q, want one", e.lines())
		}
	}
	t.Run("no restart", func(t *testing.T) {
		e, item := prompt(t)
		e.agentState("working")
		e.twin.DeliverLines(ctx)
		if e.port.delivered() != 0 {
			t.Fatal("the retry of the held line types it")
		}
		once(e, item, rmTempText)
	})
	t.Run("a restart", func(t *testing.T) {
		e, item := prompt(t)
		restart(e)
		e.agentState("working")
		e.twin.DeliverLines(ctx)
		once(e, item, rmTempText)
	})
	t.Run("a restart while it was typed", func(t *testing.T) {
		e, item := prompt(t)
		_, err := e.db.Exec(`UPDATE watchman_lines SET delivery = 'sending', delivered_at = ?`, time.Now().UTC().Format(time.RFC3339))
		e.must(err)
		restart(e)
		e.agentState("working")
		e.twin.DeliverLines(ctx)
		once(e, item, "If you have not seen this yet: "+rmTempText)
	})
	t.Run("a failed read", func(t *testing.T) {
		e, item := prompt(t)
		_, err := e.db.Exec(`ALTER TABLE watchman_arming RENAME TO gone`)
		e.must(err)
		e.promptGone()
		e.twin.DeliverLines(ctx)
		_, err = e.db.Exec(`ALTER TABLE gone RENAME TO watchman_arming`)
		e.must(err)
		if e.port.delivered() != 0 {
			t.Fatal("typed though nobody knows whether the session is handed over")
		}
		e.twin.DeliverLines(ctx)
		once(e, item, rmTempText)
	})
	t.Run("lost after it was typed", func(t *testing.T) {
		e, _ := prompt(t)
		e.twin.DeliverLines(ctx) // as the daemon's first pass
		e.port.outcome, e.port.reason = askanswer.DeliverNoSession, askanswer.DeliverLostAfterPaste
		e.promptGone()
		e.port.outcome, e.port.reason = "", ""
		e.twin.DeliverLines(ctx)
		e.twin.DeliverLines(ctx)
		if e.port.delivered() != 1 {
			t.Fatalf("lines = %q: typed again at once", e.lines())
		}
	})
	t.Run("taken back meanwhile", func(t *testing.T) {
		e, _ := prompt(t)
		e.disarm()
		restart(e)
		e.agentState("working")
		e.twin.DeliverLines(ctx)
		e.arm()
		e.twin.DeliverLines(ctx)
		if e.port.delivered() != 0 {
			t.Fatalf("lines = %q", e.lines())
		}
	})
}
