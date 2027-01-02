package sources

import (
	"context"
	"errors"
	"fmt"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/chatengine"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/hub/platform"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/policy"
	"watchtower/internal/watchmangoal"
)

// Runner is a background loop of a source: the runtime starts Run in its own
// goroutine and cancels it with the hub.
type Runner interface {
	Run(ctx context.Context) error
}

// Config is everything All needs to build the hub's sources. DB, Store,
// Watches, Sealer, Mode and AssetDir are required; the rest has the defaults
// its source documents (Now nil = time.Now, Live nil = nothing live, Away nil
// = always away, Active nil = always, Location nil = time.Local).
type Config struct {
	DB      *db.DB
	Store   *state.Store
	Watches handlers.ChatWatches
	Sealer  LocalSealer
	// Mode is the MobileSync scope: "allowed" or "workbench_only".
	Mode string
	// AssetDir stages the sealed segments.json files of meeting_transcript
	// (only used in "allowed" mode); it must be a dedicated directory, the first
	// call sweeps its *.asset files.
	AssetDir string

	Home         string
	DefaultAgent func() agentkind.Kind
	Live         func() Liveness
	Away         platform.Away
	// View (nil = none) is the Desktop's view: the sessions in its Undo
	// batch, which are neither published nor alerted, and the background
	// counts it shows over (TerminalSessionOptions.View).
	View   func() (hidden map[int64]bool, displayOver map[int64]ShownOver)
	Active func() bool
	// Starting (nil = nothing is starting) is TerminalSessionOptions.Starting.
	Starting func(sessionID int64) bool
	// Activity (nil = none) reads what a session's agent does at the moment,
	// for the watchman_session slice's progress.
	Activity watchmangoal.ActivityFunc
	// AgentEnv is the session chat's Env (SessionChatOptions).
	AgentEnv     harness.Env
	OnChatChange func()
	// OnChatRead (nil = none) is the session chat's OnRead.
	OnChatRead func(id string, readAt time.Time, changed bool)
	// OnReportChange and OnGitChange (nil = none) are the report runner's
	// and the git refresher's OnChange.
	OnReportChange func()
	OnGitChange    func()
	// ReportFetch and GitFetch (nil = the in-process reads) are test seams.
	ReportFetch ReportFetch
	GitFetch    GitFetch
	// RunnerGap (0 = the standard 5 s) is a test seam: the report runner's
	// and the git refresher's minimum gap between two passes.
	RunnerGap time.Duration
	Now       func() time.Time
	Location  *time.Location

	// ChatWatches (nil = a new registry, returned in Set.ChatWatches) is
	// what the chat handlers write and the chat sources publish; ChatEngine
	// (nil = chat off: the chat sources publish nothing) is the daemon's
	// chat engine they read; ChatModels (nil = RegistryChatModels) is the
	// composer's model list; ChatRouting (nil = no `routing` on chat_list)
	// reads the routing pill's catalog.
	ChatWatches *ChatWatches
	ChatEngine  ChatReader
	ChatModels  func() []ChatModel
	ChatRouting func(context.Context) *chatengine.RoutingCatalog

	// InboxFeed (nil = no Inbox on the phone) builds the Inbox feed for
	// inbox_folder, inbox_card and inbox_brief_day (published only under
	// "allowed"); the brief days are its Day requests.
	InboxFeed InboxFeed
	// Tune (nil = no Inbox Tune on the phone) is the tune_feed source's
	// wiring, published only under "allowed"; its Grant is the hub state's
	// AnyChatPhone and its Watches (nil = a new registry, returned in
	// Set.TuneWatches) the Tune sheet's requests.
	Tune *TuneFeedOptions
	// Orchestrator (nil = no orchestrator on the phone) is the wiring of
	// orchestrator_feed and orchestrator_setup (both modes; its Now this
	// Config's).
	Orchestrator *OrchestratorOptions
	// PlanUsageEnabled (nil = enabled) and UsageSpend (nil = no spend) are
	// the usage source's plan limits setting and AI spend (#2819),
	// published only under "allowed".
	PlanUsageEnabled func() (bool, error)
	UsageSpend       func(ctx context.Context, now time.Time) (UsageSpend, error)
	// Notify (nil = deliver, phone mode away) is the owner's notification
	// rules the work alerts are gated by (WorkAlertConfig.Notify).
	Notify NotifyRule
	// NotificationSettings (nil = no notification_settings slice) reads the
	// notification settings the phone's screen shows and changes
	// (notifications.get through the daemon's tower); published under both
	// modes.
	NotificationSettings NotificationSettingsRead
	// MacLoad (nil = no mac_load slice) is this Mac's load, published under
	// both modes.
	MacLoad *MacLoad
}

// Set is the hub's sources and what the runtime must start and tell.
type Set struct {
	// Sources are the slices to publish (hub.Options.Sources returns them);
	// the hub adds device_grant and heartbeat itself.
	Sources []slices.Source
	// Runners must each be started with Run in a goroutine of the hub's
	// lifetime: the session chat, the session report and the git refresher.
	// None in the set when the mode keeps no workbench source.
	Runners []Runner
	// Report, Git, Chat and Timeline are the pieces the runtime wires to the
	// handlers and to session-state changes (SessionStateChanged on Report
	// and Git, Observe on Timeline); nil when not built.
	Report   *SessionReportRunner
	Git      *GitRefresher
	Chat     *SessionChatSource
	Timeline *TimelineSource
	// Sessions is the terminal_session source: the handlers' SessionWindows
	// (what the phone may ask a chat or a report of).
	Sessions *TerminalSessionSource
	// Staged is the meeting_transcript source's staged-asset reset (nil
	// unless the mode publishes transcripts).
	Staged StagedAssets
	// ChatWatches is the AI chat's request registry the handlers write
	// (nil unless the mode publishes the chat).
	ChatWatches *ChatWatches
	// TuneWatches is the Inbox Tune sheet's request registry the handlers
	// write (nil unless tune_feed is published).
	TuneWatches *ChatWatches
}

// StagedAssets forgets what a source staged after the runtime removed its
// files (an iCloud account change): its next Items stages anew.
type StagedAssets interface{ ForgetStaged() }

// WorkbenchOnlyKinds is what All publishes under MobileSync =
// workbench_only, in AllKinds order; the hub adds its own heartbeat and
// device_grant.
var WorkbenchOnlyKinds = []slices.Kind{
	"workbench", "workbench_target", "workbench_comment", "terminal_session", "owner_ask", "session_report",
	"session_timeline", slices.KindAskAlert, "permission_request", slices.KindSessionChat, slices.KindWatchmanSession,
	slices.KindOrchestratorFeed, slices.KindOrchestratorSetup, slices.KindNotificationSettings,
	slices.KindMacLoad,
}

// ChangeTables maps each watchtower.db table a database-backed source reads
// to the kinds it feeds (the hub's data_version watch, spec §9). The
// runner-fed kinds (session_chat, session_report), the sidecar-backed
// recording_job, the request-fed chat_page and chat_search (built once
// per request) and mac_load (its own files) are not here: their own loops and nudges publish them. No
// chat_* table is here either (unified chat §6.4): every chat write goes
// through the daemon's engine, whose OnChange publishes chat_list and
// chat_feed; agent_actions stays, as a tool's proposal is written by the
// session's MCP process, not the engine. tune_feed rides on agent_actions
// too: that makes it a database kind, which every commit of another process
// marks dirty (the Mac's Tune turns and decisions), with no chat_* key; and
// on session_messages, whose rows are the state of a goal chat's lines to
// agents. spec_reviews feeds every kind whose
// read hides the author loop's asks (askVisible) or reads the loop round
// (db.SpecLoopRoundSQL): a queue or a reveal writes only that table (#1945).
var ChangeTables = withOrchestratorTables(withInboxTables(map[string][]slices.Kind{
	"projects":                  {"workbench", slices.KindWatchmanSession},
	"automations":               {"workbench"},
	"automation_runs":           {"workbench"},
	"targets":                   {"workbench", "workbench_target", "terminal_session", "session_timeline", "calendar_event", slices.KindAskAlert, slices.KindWatchmanSession}, // the session window keeps what an armed target covers
	"target_status_history":     {"workbench_target", "session_timeline", slices.KindWatchmanSession},
	"workbench_board_columns":   {"workbench_target"},
	"terminal_session_targets":  {"workbench_target", "session_timeline", slices.KindWatchmanSession}, // tasks under another target
	"project_comments":          {"workbench_target", "workbench_comment"},
	"terminal_sessions":         {"workbench", "workbench_target", "terminal_session", "session_timeline", "permission_request", slices.KindWatchmanSession},
	"owner_asks":                {"workbench", "workbench_target", "terminal_session", "session_timeline", "owner_ask", slices.KindAskAlert, slices.KindWatchmanSession},
	"spec_reviews":              {"workbench", "workbench_target", "terminal_session", "session_timeline", "owner_ask", slices.KindAskAlert, slices.KindWatchmanSession},
	"permission_requests":       {"permission_request", slices.KindAskAlert, slices.KindWatchmanSession},
	"watchman_arming":           {"workbench", "terminal_session", "session_timeline", slices.KindAskAlert, slices.KindWatchmanSession}, // the session window keeps covered sessions
	"watchman_goals":            {slices.KindWatchmanSession, slices.KindAskAlert},
	"watchman_criteria":         {slices.KindWatchmanSession},
	"watchman_criterion_events": {slices.KindWatchmanSession},
	"watchman_criterion_tasks":  {slices.KindWatchmanSession}, // the tasks a criterion waits for
	"watchman_items":            {slices.KindWatchmanSession},
	"watchman_stalls":           {slices.KindWatchmanSession}, // a task's parked stall
	"watchman_long_calls":       {slices.KindWatchmanSession}, // the card about a task's long call
	"watchman_instructions":     {slices.KindWatchmanSession},
	"session_decisions":         {slices.KindWatchmanSession}, // what the owner decided in the goal chat
	"watchman_project_settings": {slices.KindWatchmanSession},
	"review_rounds":             {slices.KindWatchmanSession},                                           // a task's commits and what it serves
	"workbench_pr_states":       {slices.KindWatchmanSession},                                           // a task's PR
	"session_messages":          {slices.KindChatFeed, slices.KindTuneFeed, slices.KindWatchmanSession}, // a line to an agent: its card, its task
	"calendar_events":           {"calendar_event"},
	"meeting_prep_cache":        {"calendar_event"},
	"meeting_transcripts":       {"calendar_event", "meeting_transcript"},
	"meeting_recaps":            {"meeting_transcript"},
	"agent_actions":             {slices.KindChatList, slices.KindChatFeed, slices.KindTuneFeed},
	"plan_usage_status":         {slices.KindUsage},
	"llm_calls":                 {slices.KindUsage},
	// The notification rules gate ask_alert (route, pause, quiet hours,
	// phone_mode) and are what notification_settings shows; the outbox
	// feeds ask_alert's notices.
	"notification_routes":   {slices.KindAskAlert, slices.KindNotificationSettings},
	"notification_settings": {slices.KindAskAlert, slices.KindNotificationSettings},
	"notification_events":   {slices.KindAskAlert},
}))

// orchestratorTables are the tables the orchestrator slices read (#2731):
// orchestrator.Feed's for the feed, orchestrator.Setup's for the setup.
var orchestratorTables = map[slices.Kind][]string{
	slices.KindOrchestratorFeed: {"projects", "watchman_items", "session_decisions", "terminal_sessions", "watchman_arming", "targets"},
	slices.KindOrchestratorSetup: {"projects", "workbench_board_columns", "watchman_project_settings", "watchman_instructions",
		"watchman_extra_limits", "watchman_arming", "terminal_sessions", "targets", "watchman_workbenches", "watchman_precedents",
		"watchman_backtests", "watchman_backtest_rows"},
}

// withOrchestratorTables adds the orchestrator kinds to orchestratorTables'.
func withOrchestratorTables(m map[string][]slices.Kind) map[string][]slices.Kind {
	for _, kind := range []slices.Kind{slices.KindOrchestratorFeed, slices.KindOrchestratorSetup} {
		for _, table := range orchestratorTables[kind] {
			m[table] = append(m[table], kind)
		}
	}
	return m
}

// withInboxTables adds inbox_folder, inbox_card and inbox_brief_day to every
// table inbox.feed reads (inboxfeed.ChangeTables, its registration's).
func withInboxTables(m map[string][]slices.Kind) map[string][]slices.Kind {
	for _, table := range inboxfeed.ChangeTables {
		m[table] = append(m[table], slices.KindInboxFolder, slices.KindInboxCard, slices.KindInboxBriefDay)
	}
	return m
}

// All assembles the sources of a MobileSync scope (MDM POLICY-03, spec §9):
//   - workbench_only: the workbench family (workbench, workbench_target,
//     workbench_comment), terminal sessions and what Watchman has of
//     them (watchman_session), the timeline, asks, permission
//     requests, alerts, the session chat, the report and, when
//     Orchestrator is set, the orchestrator's log and setup
//     (orchestrator_feed, orchestrator_setup) and, when
//     NotificationSettings is set, the notification settings
//     (notification_settings: the phone's own alerts, not company data)
//     and, when MacLoad is set, this Mac's load (mac_load: no company data
//     either);
//   - allowed: those plus calendar events, meeting transcripts, recording
//     jobs, the AI chat (chat_list, chat_feed, chat_page, chat_search), the
//     Inbox (inbox_folder, inbox_card, inbox_brief_day, when InboxFeed is
//     set) and the plan limits and AI spend (usage): company data, so
//     never under workbench_only;
//   - any other mode (off, unknown): nothing; unknown modes fail closed on
//     purpose, so a mistyped policy never widens what the phone sees.
//
// The hub's own device_grant and heartbeat are not in the set.
// goalChatText says whether a phone may read the Watchman goal chat's text:
// the gates of the tune_feed record (MobileSync allowed, a Tune wiring whose
// chat capability is on) and every linked phone holding the chat grant.
func (c Config) goalChatText() (bool, error) {
	if c.Mode != policy.MobileAllowed || c.Tune == nil || c.Tune.Available == nil || !c.Tune.Available() {
		return false, nil
	}
	// The alert is one record every phone reads: the text goes only where
	// every linked phone may read the chat.
	return c.Store.AllChatPhones()
}

func All(c Config) (*Set, error) {
	switch {
	case c.DB == nil:
		return nil, errors.New("hub slices: sources need the database")
	case c.Store == nil:
		return nil, errors.New("hub slices: sources need the hub state")
	case c.Sealer == nil:
		return nil, errors.New("hub slices: sources need a sealer")
	}
	set := &Set{}
	switch c.Mode {
	case policy.MobileAllowed, policy.MobileWorkbenchOnly:
	default:
		return set, nil
	}
	now := c.Now
	if now == nil {
		now = time.Now
	}

	git := NewGitRefresher(c.DB, GitRefresherOptions{Active: c.Active, Now: now, OnChange: c.OnGitChange, Fetch: c.GitFetch, MinimumGap: c.RunnerGap})
	var report *SessionReportRunner
	sessions := TerminalSessions(c.DB, TerminalSessionOptions{
		Liveness: c.Live,
		ReportSummary: func(workbenchID, sessionID int64) (ReportSummary, bool) {
			if report == nil {
				return ReportSummary{}, false
			}
			return report.Summary(workbenchID, sessionID)
		},
		Now:      now,
		View:     c.View,
		Starting: c.Starting,
	})
	report, err := SessionReport(c.DB, SessionReportOptions{Sessions: sessions, Store: c.Store, Sealer: c.Sealer, Active: c.Active, Now: now, OnChange: c.OnReportChange, Fetch: c.ReportFetch, MinimumGap: c.RunnerGap})
	if err != nil {
		return nil, err
	}
	timeline, err := SessionTimeline(c.DB, TimelineOptions{
		Sessions: sessions, Store: c.Store, Sealer: c.Sealer, Reports: report.Reports, Now: now,
	})
	if err != nil {
		return nil, err
	}
	chat := SessionChat(c.Watches, c.DB, SessionChatOptions{Env: c.AgentEnv, Liveness: c.Live, Active: c.Active, OnChange: c.OnChatChange, OnRead: c.OnChatRead, Now: now})

	set.Report, set.Git, set.Chat, set.Timeline, set.Sessions = report, git, chat, timeline, sessions
	set.Runners = []Runner{chat, report, git}
	set.Sources = []slices.Source{
		Workbench(c.DB, WorkbenchOptions{Home: c.Home, GitStatus: git.Status, Sessions: sessions, DefaultAgent: c.DefaultAgent, Now: now}),
		WorkbenchTargets(c.DB, now),
		WorkbenchComments(c.DB, now),
		sessions,
		WatchmanSession(c.DB, sessions, WatchmanSessionOptions{Activity: c.Activity, Active: c.Active, Live: c.Live, Now: now, Location: c.Location}),
		timeline,
		OwnerAsk(c.DB, now),
		PermissionRequest(c.DB, c.Live, now),
		WorkAlert(WorkAlertConfig{DB: c.DB, Store: c.Store, Away: c.Away, Live: c.Live, View: c.View, Now: now, ChatText: c.goalChatText,
			Notify: c.Notify, WorkbenchOnly: c.Mode == policy.MobileWorkbenchOnly}),
		chat,
		report.Source(),
	}
	if c.Orchestrator != nil {
		orch := *c.Orchestrator
		orch.Now = now
		set.Sources = append(set.Sources, OrchestratorFeed(c.DB, orch), OrchestratorSetup(c.DB, orch))
	}
	if c.NotificationSettings != nil {
		set.Sources = append(set.Sources, NotificationSettings(c.NotificationSettings))
	}
	if c.MacLoad != nil {
		set.Sources = append(set.Sources, c.MacLoad)
	}

	if c.Mode == policy.MobileAllowed {
		cal := CalendarOptions{Now: now, Location: c.Location}
		if c.AssetDir == "" {
			return nil, errors.New("hub slices: meeting_transcript needs an asset directory")
		}
		transcripts, err := MeetingTranscript(c.DB, TranscriptOptions{CalendarOptions: cal, AssetDir: c.AssetDir, Store: c.Store})
		if err != nil {
			return nil, err
		}
		jobs, err := RecordingJob(c.Store, now)
		if err != nil {
			return nil, fmt.Errorf("hub slices: %w", err)
		}
		set.Sources = append(set.Sources, CalendarEvent(c.DB, cal), transcripts, jobs)
		if st, ok := transcripts.(StagedAssets); ok {
			set.Staged = st
		}
		watches := c.ChatWatches
		if watches == nil {
			watches = NewChatWatches()
		}
		feed := ChatFeedOptions{Watches: watches, Grant: c.Store.AnyChatPhone, Now: now}
		set.ChatWatches = watches
		set.Sources = append(set.Sources,
			ChatList(c.ChatEngine, ChatListOptions{Grant: c.Store.AnyChatPhone, Models: c.ChatModels, Routing: c.ChatRouting}),
			ChatFeed(c.ChatEngine, feed), ChatPage(c.ChatEngine, feed), ChatSearch(c.ChatEngine, feed))
		if c.InboxFeed != nil {
			set.Sources = append(set.Sources, InboxSource(c.InboxFeed, now)...)
		}
		if c.Tune != nil {
			tune := *c.Tune
			if tune.Watches == nil {
				tune.Watches = NewChatWatches()
			}
			tune.Grant, tune.Now = c.Store.AnyChatPhone, now
			set.TuneWatches = tune.Watches
			set.Sources = append(set.Sources, TuneFeed(c.DB, tune))
		}
		set.Sources = append(set.Sources, Usage(UsageOptions{DB: c.DB, PlansEnabled: c.PlanUsageEnabled, Spend: c.UsageSpend, Now: now}))
	}
	return set, nil
}
