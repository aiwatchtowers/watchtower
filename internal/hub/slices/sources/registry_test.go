package sources

import (
	"context"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/policy"
	"watchtower/internal/tower/api"
)

func registryKinds(t *testing.T, mode string) []string {
	t.Helper()
	set, err := All(Config{
		DB: openDB(t), Store: openSidecar(t), Watches: handlers.NewChatWatchRegistry(), Sealer: newSealer(t),
		Mode: mode, AssetDir: filepath.Join(t.TempDir(), "assets"),
		InboxFeed:            func(context.Context, inboxfeed.Options) (api.Feed, error) { return api.Feed{}, nil },
		Orchestrator:         &OrchestratorOptions{},
		MacLoad:              newMacLoadEnv(t).open(),
		NotificationSettings: func(context.Context) (api.NotificationsState, error) { return api.NotificationsState{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, s := range set.Sources {
		kinds = append(kinds, string(s.Kind()))
	}
	sort.Strings(kinds)
	return kinds
}

var workbenchOnlyKinds = []string{"ask_alert", "mac_load", "notification_settings", "orchestrator_feed", "orchestrator_setup", "owner_ask",
	"permission_request", "session_chat", "session_report", "session_timeline", "terminal_session", "watchman_session", "workbench",
	"workbench_comment", "workbench_target"}

func TestWorkbenchOnlyPublishesNoCalendarOrTranscripts(t *testing.T) {
	got := registryKinds(t, policy.MobileWorkbenchOnly)
	if strings.Join(got, ",") != strings.Join(workbenchOnlyKinds, ",") {
		t.Errorf("workbench_only kinds = %v", got)
	}
	for _, k := range got {
		if k == "calendar_event" || k == "meeting_transcript" || k == "recording_job" || strings.HasPrefix(k, "chat_") {
			t.Errorf("%s published in workbench_only", k)
		}
	}
}

func TestAllowedAddsCalendarTranscriptsAndRecordingJobs(t *testing.T) {
	got := registryKinds(t, policy.MobileAllowed)
	want := append(append([]string(nil), workbenchOnlyKinds...), "calendar_event", "meeting_transcript", "recording_job",
		"chat_list", "chat_feed", "chat_page", "chat_search", "inbox_folder", "inbox_card", "inbox_brief_day",
		"usage")
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("allowed kinds = %v", got)
	}
}

// usage (plan limits and AI spend, #2819) is published only under allowed
// (D9): a workbench_only hub builds no usage source.
func TestWorkbenchOnlyPublishesNoUsage(t *testing.T) {
	if got := registryKinds(t, policy.MobileWorkbenchOnly); slices.Contains(got, "usage") {
		t.Errorf("usage published in workbench_only: %v", got)
	}
	if got := registryKinds(t, policy.MobileAllowed); !slices.Contains(got, "usage") {
		t.Errorf("usage missing in allowed: %v", got)
	}
}

// The twin of testOffToWorkbenchOnlyStartsTheHubRestricted: a hub that was
// off and is switched to workbench_only starts with the restricted set, and
// off and unknown modes build nothing.
// TestNotificationSettingsSource_PublishedUnderWorkbenchOnly: the phone's
// notification settings are no company data, so both modes publish them
// (deviation 8); without a tower to read them there is no source.
func TestNotificationSettingsSource_PublishedUnderWorkbenchOnly(t *testing.T) {
	for _, mode := range []string{policy.MobileWorkbenchOnly, policy.MobileAllowed} {
		if got := registryKinds(t, mode); !slices.Contains(got, "notification_settings") {
			t.Errorf("%s: notification_settings missing from %v", mode, got)
		}
	}
	if !slices.Contains(WorkbenchOnlyKinds, "notification_settings") {
		t.Error("the hub's workbench_only filter drops notification_settings")
	}
	set, err := All(Config{
		DB: openDB(t), Store: openSidecar(t), Watches: handlers.NewChatWatchRegistry(), Sealer: newSealer(t), Mode: policy.MobileWorkbenchOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range set.Sources {
		if s.Kind() == "notification_settings" {
			t.Fatal("a notification_settings source without a read")
		}
	}
}

// The Mac's load is no company data either: both modes publish it, while
// usage stays out of workbench_only (TestWorkbenchOnlyPublishesNoUsage).
func TestMacLoadSource_PublishedUnderWorkbenchOnly(t *testing.T) {
	for _, mode := range []string{policy.MobileWorkbenchOnly, policy.MobileAllowed} {
		if got := registryKinds(t, mode); !slices.Contains(got, "mac_load") {
			t.Errorf("%s: mac_load missing from %v", mode, got)
		}
	}
	if !slices.Contains(WorkbenchOnlyKinds, "mac_load") {
		t.Error("the hub's workbench_only filter drops mac_load")
	}
}

func TestPolicyOffToWorkbenchOnlyStartsRestricted(t *testing.T) {
	if got := registryKinds(t, policy.MobileOff); len(got) != 0 {
		t.Errorf("off kinds = %v", got)
	}
	if got := registryKinds(t, "bogus"); len(got) != 0 {
		t.Errorf("an unknown mode must fail closed: %v", got)
	}
	if got := registryKinds(t, policy.MobileWorkbenchOnly); strings.Join(got, ",") != strings.Join(workbenchOnlyKinds, ",") {
		t.Errorf("restricted start = %v", got)
	}
}

func TestAllRunnersAreTheThreeLoops(t *testing.T) {
	set, err := All(Config{
		DB: openDB(t), Store: openSidecar(t), Watches: handlers.NewChatWatchRegistry(), Sealer: newSealer(t), Mode: policy.MobileWorkbenchOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Runners) != 3 || set.Report == nil || set.Git == nil || set.Chat == nil || set.Timeline == nil || set.Sessions == nil {
		t.Errorf("runners %d", len(set.Runners))
	}
}

// Starting reaches the terminal_session slice All builds: without it the phone
// would offer a new session in the middle of a start.
func TestAllTellsTheSessionsWhatIsStarting(t *testing.T) {
	d := openDB(t)
	project := insertWorkbench(t, d, "acme", "/tmp/acme")
	placed := insertSession(t, d, project, sessionSeed{})
	other := insertSession(t, d, project, sessionSeed{})
	set, err := All(Config{
		DB: d, Store: openSidecar(t), Watches: handlers.NewChatWatchRegistry(), Sealer: newSealer(t), Mode: policy.MobileWorkbenchOnly,
		Starting: func(id int64) bool { return id == placed },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range set.Sources {
		if s.Kind() != "terminal_session" {
			continue
		}
		if all := payloads(t, s); all[placed]["starting"] != true || all[other]["starting"] != false {
			t.Fatalf("starting = %v and %v, want true and false", all[placed]["starting"], all[other]["starting"])
		}
		return
	}
	t.Fatal("no terminal_session source")
}

func TestAllNeedsItsInputs(t *testing.T) {
	if _, err := All(Config{Mode: policy.MobileAllowed}); err == nil {
		t.Error("no database must be refused")
	}
	if _, err := All(Config{DB: openDB(t), Store: openSidecar(t), Sealer: newSealer(t), Watches: handlers.NewChatWatchRegistry(), Mode: policy.MobileAllowed}); err == nil {
		t.Error("allowed without an asset directory must be refused")
	}
}

// WorkbenchOnlyKinds is the set All builds under workbench_only (the hub's
// MobileSync filter and wipe read it).
func TestWorkbenchOnlyKindsIsTheRestrictedSet(t *testing.T) {
	var want []string
	for _, k := range WorkbenchOnlyKinds {
		want = append(want, string(k))
	}
	sort.Strings(want)
	if strings.Join(want, ",") != strings.Join(workbenchOnlyKinds, ",") {
		t.Errorf("WorkbenchOnlyKinds = %v, All builds %v", want, workbenchOnlyKinds)
	}
}

// Every database-backed kind All builds is fed by a ChangeTables table, so
// the data_version watch marks it dirty; the runner-fed and sidecar kinds
// are not.
func TestChangeTablesCoverTheDatabaseKinds(t *testing.T) {
	fed := map[string]bool{}
	for _, kinds := range ChangeTables {
		for _, k := range kinds {
			fed[string(k)] = true
		}
	}
	for _, k := range registryKinds(t, policy.MobileAllowed) {
		runnerFed := k == "session_chat" || k == "session_report" || k == "recording_job" || k == "chat_page" || k == "chat_search" || k == "mac_load"
		if fed[k] == runnerFed {
			t.Errorf("%s: in ChangeTables = %v", k, fed[k])
		}
	}
}
