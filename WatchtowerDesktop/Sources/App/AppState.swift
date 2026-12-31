import SwiftUI
import GRDB
import Observation
import os
import WatchtowerCore
import WatchtowerInterface
import WatchtowerSync
import ChatUI
import ChatWire

@MainActor
@Observable
final class AppState {
    /// The one app-wide instance. The App struct seeds its `@State` from it,
    /// so "the SwiftUI-managed AppState" and "the one the app delegate
    /// bootstraps before any window exists" are the same object by
    /// construction — the stale-`@State`-copy trap the H5 note in
    /// `WatchtowerApp` describes cannot arise. Tests still construct their own
    /// `AppState()` instances.
    static let shared = AppState()
    var selectedDestination: SidebarDestination = .home {
        didSet {
            inboxSetup.destinationSet()
            if selectedDestination != oldValue { closeScreenHelp() }
        }
    }
    let inboxSetup = InboxSetupCenter() // the Inbox's one setup and when its tab shows it (`AppState+InboxSetup`)
    var chatPanel: ChatPanelKind? // the chat panel over the current tab: the ⌘/ chat or help (`AppState+HelpChat`)
    let helpChat = HelpChatState() // the help chat's model and what goes with it
    let screenHelp = ScreenHelpState() // the "?" card over the tab (`AppState+ScreenHelp`)
    var welcomeTour = WelcomeTourState() // the welcome tour over the main screen (`AppState+WelcomeTour.swift`)

    /// Which feature ids are currently disabled — drives sidebar visibility,
    /// navigation fallback, and the Dashboard banner. Populated by the
    /// Feature Manager service (wired in separately); empty until then.
    let featureVisibility = FeatureVisibilityStore()

    var databaseManager: DatabaseManager?

    /// Publishes the open workbench for the Stream Deck plugin. Nil until the
    /// running app sets it, before any database opens.
    @ObservationIgnored var streamDeckWorkbench: StreamDeckWorkbenchPublisher?
    var errorMessage: String?
    /// Workspaces the launch-time DB open refused to choose between (no
    /// `active_workspace`, several databases). Non-empty → `NavigationRoot`
    /// shows `AmbiguousWorkspaceView` instead of the app.
    var ambiguousWorkspaces: [String] = []
    /// Non-nil when the CLI binary store could not be synced this launch. The
    /// path resolver rejects a store copy that does not match the bundled CLI,
    /// so this launch runs the CLI (daemon included) straight from the app
    /// bundle instead — correct, but a rebuild of the app while it runs can
    /// then invalidate a live process's code signature.
    var cliStoreError: String?

    /// The app's one daemon handle: the tray status line, Settings' read-only
    /// status section, and the launch-time `ensureDaemonRunning()` all read and
    /// write this instance, so a start/stop failure is visible wherever the
    /// daemon is shown (house rule: state behind surviving surfaces lives in
    /// AppState). Its path lookup is deliberately deferred until after the CLI
    /// binary store has been synced — see `initialize()`.
    let daemonManager = DaemonManager()
    let uiVisibility = UIVisibilityCenter() // board #731, `applyUIVisibility`
    /// The organization policy forced through the MDM (#608). Read only once `initialize()` starts it,
    /// so a test that never initializes never reads this Mac's managed preferences.
    let managedPolicy: ManagedPolicyCenter
    @ObservationIgnored private(set) lazy var backgroundAIRefresher = makeBackgroundAIRefresher() // #1886, started with the policy
    var backgroundAIConsentSheet = BackgroundAIConsentSheet() // #1886, AppState+BackgroundAI
    @ObservationIgnored lazy var localOnlySettings = makeLocalOnlySettings() // a write or a test outlives the Settings window; tests set their own
    @ObservationIgnored private(set) lazy var localModelSetup = makeLocalModelSetup() // a download outlives the sheet and Settings
    var localOnly = LocalOnlySettings.off // for what a screen draws, `reloadLocalOnly()`; a press reads the file itself
    var isDBAvailable: Bool { databaseManager != nil }

    /// Live per-feature readiness behind the tabs' empty states, here so a
    /// reading survives tab switches. Started with the main app's DB wiring.
    /// Lazy only because it reads `daemonManager` and `featureVisibility`;
    /// `readinessEnvironmentOverride`, set before first use, replaces the
    /// live environment in tests.
    @ObservationIgnored private(set) lazy var readinessCenter = ReadinessCenter(
        environment: readinessEnvironmentOverride ?? makeLiveReadinessEnvironment()
    )
    @ObservationIgnored private(set) lazy var modules = makeModuleStateStore() // Try, Remove, Bring Back (`AppState+Modules`)

    /// The Home snapshot and the Getting ready memory, here so a read
    /// survives tab switches. Started with the main app's DB wiring, right
    /// after `readinessCenter`, whose readings it builds on.
    /// `homeEnvironmentOverride` and `homeDefaultsOverride`, set before first
    /// use, replace the live environment and `.standard` in tests.
    @ObservationIgnored private(set) lazy var homeCenter = HomeCenter(
        readiness: readinessCenter, environment: homeEnvironmentOverride ?? LiveHomeEnvironment(appState: self),
        store: GettingReadyStore(defaults: homeDefaultsOverride ?? .standard),
        switchStore: HomeSwitchStore(defaults: homeDefaultsOverride ?? .standard)
    )
    @ObservationIgnored private(set) lazy var homeInbox = makeHomeInbox() // Waiting for you (`AppState+HomeInbox`)

    /// Home's Learn Watchtower zone (#718): the guide's cards and the seen
    /// state. Started with the main app's DB wiring, after `homeCenter`.
    @ObservationIgnored private(set) lazy var learnCenter = LearnCenter(environment: LiveLearnEnvironment(appState: self)) {
        try await LiveLearnEnvironment.loadCatalog()
    }
    /// Onboarding was finished before this launch (`LearnVersionPolicy`):
    /// the local step at init, or the database profile `reconcileOnboarding`
    /// restores it from — never this launch's own onboarding finishing.
    @ObservationIgnored private(set) var learnOnboardingFinishedAtLaunch: Bool

    /// The owner (`OwnerQueries.resolve`, OWNER-01); unknown → `NoOwnerEmptyState` (OWNER-02). Re-read on
    /// DB open, account reloads and Day Plan/Briefings/Inbox appear (the daemon fills Jira's cross-process).
    private(set) var owner: Owner = .unknown
    private(set) var ownerPendingSource: String? // owner unknown: the source still to report it (`pendingIdentitySource`)

    var settingsTab: SettingsTab = .general // the Settings window's selected tab: an in-app link opens Settings on it
    var settingsAnchor: SettingsAnchor? // a section the tab scrolls to once it shows (the tab clears it)
    var selectedConnection: ConnectionService? { didSet { if selectedConnection != .jira { jiraDrillIn = nil } } } // open service; nil: overview
    var connectionPages: [ConnectionService: ConnectionPage] = [:] // each service's page, in memory only (`connectionPage(_:)`)
    var jiraDrillIn: JiraDetailItem? // in place of Jira's page: a board's profile (Boards) or the features detail (Sync)
    @ObservationIgnored lazy var connectAssistant = ConnectAssistantWiring(app: self) // #2133: the panel, sessions, drivers
    @ObservationIgnored private(set) lazy var slackAuthFlow = SlackAuthFlowState() // a connect survives leaving the tab
    @ObservationIgnored private(set) lazy var slackAppSetup = SlackAppSetupModel { Self.slackLineStream() } // #1709 S3; no process under XCTest
    /// The company setup wizard (#1887 C1): here, so a check or a Slack run outlives the page; its own wizard-mode Slack engine. Settable for tests.
    @ObservationIgnored lazy var companySetup = CompanySetupWizardModel(
        makeStreamer: { Self.slackLineStream() }, slack: SlackAppSetupModel(makeStreamer: { Self.slackLineStream() }, mode: .wizard))
    @ObservationIgnored lazy var companiesZone = CompaniesZoneModel { Self.slackLineStream() } // #1887 C3: outlives the tab
    @ObservationIgnored lazy var companyInvite = CompanyInviteModel { Self.slackLineStream() } // #2184: the Invite page; settable for tests
    @ObservationIgnored lazy var ownGoogleProject = makeOwnGoogleProject { Self.slackLineStream() } // #1887 C4: outlives the page
    @ObservationIgnored lazy var atlassianToken = AtlassianTokenFormModel { Self.slackLineStream() } // #1887 C5: a check outlives its sheet
    @ObservationIgnored var connectionAccountsReadAt: Date? // `refreshConnectionAccountsIfStale`'s clock
    /// The one config.yaml copy Settings and the Connections tab edit (no stale overwrite); a test may set it.
    @ObservationIgnored weak var observedProviderConnection: ProviderConnection?
    @ObservationIgnored weak var observedRoutingApplication: ProviderRoutingApplication?
    @ObservationIgnored lazy var sharedConfig = makeSharedConfig() {
        didSet { observedRoutingApplication = sharedConfig.routingApplication; observedProviderConnection = sharedConfig.providerConnection }
    }
    /// True while initialize() is running (before DB and onboarding check complete).
    var isLoading: Bool = true

    /// Whether onboarding (Goals → Connect) is on screen.
    var needsOnboarding: Bool = false { didSet { if oldValue, !needsOnboarding { showPendingSlackConnect() } } }

    /// Persistent onboarding state machine — tracks which step the user is on across app restarts.
    let onboarding: OnboardingStateMachineV2

    /// Onboarding's Goals step (goals, feature selection, language, CLI
    /// check), held here so it survives the Customize screen.
    let onboardingGoals: OnboardingGoalsModel

    /// Onboarding's background Slack roster load, started from Connect.
    let peopleRoster: PeopleRosterLoad

    /// Cache for custom workspace emoji images.
    let emojiImageCache = EmojiImageCache()
    /// Map of custom emoji name → image URL, loaded from DB.
    var customEmojiMap: [String: String] = [:]

    /// App-wide registry of in-flight custom-track scans, so the "scanning"
    /// indicator survives navigating away from a track's detail.
    let trackScanCenter = TrackScanCenter()

    /// App-wide, single-slot registry for the "Split into several…" target
    /// extraction call, so its state survives the New Target sheet being
    /// closed mid-extraction.
    let targetExtractCenter = TargetExtractCenter()

    /// App-wide registry of target assistant tab containers, so a chat turn
    /// started on a target keeps streaming after the operator navigates away
    /// from (and back to) that target's detail screen. Bounded LRU; a container
    /// is never evicted while one of its tabs is working.
    let targetAssistantCenter = TargetAssistantCenter()

    /// App-wide home of the embedded assistant chats' engines (track, idea,
    /// meeting, …), so a reply keeps streaming after its screen closes or its
    /// section collapses; at most three such turns run at once. Not private:
    /// a design shot points its database chats at the fixture database.
    @ObservationIgnored let embeddedChats = EmbeddedChatEngineFactory()
    /// Once a minute: idle embedded chats and code indexes are released.
    @ObservationIgnored private var idleReleaseSweep: Timer?
    var embeddedChatCenter: EmbeddedChatCenter { embeddedChats.center }

    /// App-wide queue for a target's brainstorm chat run, so the send +
    /// streaming + execute-mode auto-apply survive the New Target sheet being
    /// dismissed and any navigation away. Its chat-VM factory is wired below
    /// once the DB pool opens.
    let targetBriefCenter = TargetBriefCenter()
    /// The Brainstorm button of a target's page: a press survives leaving it.
    let targetPageBrainstorm = TargetPageBrainstorm()

    /// App-wide, single-slot registry for meeting recording + transcription, so
    /// an in-flight recording and its transcription survive navigating away from
    /// the calendar event that started it.
    let meetingRecorderCenter = MeetingRecorderCenter()

    let dictationMic = DictationMicPresenter(controller: DictationMicController(dictation: .live)) // macOS dictation's mic at the focused field

    /// Opens the Quick Capture window. Set once, from `rootContent.onAppear`,
    /// where `@Environment(\.openWindow)` is actually available — the tray
    /// button and the global hotkey handler both call through this instead of
    /// needing their own `openWindow` (the hotkey's C callback has no
    /// SwiftUI environment to read one from at all).
    var openQuickCapture: (() -> Void)?

    /// Opens the Voices window (the `openQuickCapture` shape). Set by the
    /// scene once `@Environment(\.openWindow)` is available — wiring the
    /// window itself is Task 12; this call just exposes the hook.
    var openVoicesWindow: (() -> Void)?

    /// Opens the Settings window (the `openQuickCapture` shape) for callers
    /// with no SwiftUI environment — the update notification's click handler.
    /// Set by the scene once `@Environment(\.openSettings)` is available.
    var openSettingsWindow: (() -> Void)?

    /// Opens a main window (the `openQuickCapture` shape) for callers with
    /// no SwiftUI environment — a phone start bringing its workbench forward
    /// while no main window is open.
    var openMainWindow: (() -> Void)?

    /// App-wide, single-slot registry for meeting-recording audio playback, so
    /// only one recording's audio plays at a time regardless of how many
    /// transcript rows are expanded across the app.
    let audioPlaybackCenter = AudioPlaybackCenter()

    /// App-wide, single-slot-per-transcript registry for "generate meeting
    /// notes" runs, so the "generating…" flag survives navigating away from
    /// and back to a recording's detail (feedback: async ops need
    /// navigation-surviving state).
    let transcriptNotesCenter = TranscriptNotesCenter()

    /// App-wide per-event registry of meeting-prep runs and results, so a
    /// `meeting-prep` CLI run started from Day Plan or Calendar survives
    /// navigating away and back (same surviving-state contract).
    let meetingPrepCenter = MeetingPrepCenter()

    /// Same pattern for "generate chapters" runs (Recap tab).
    let transcriptChaptersCenter = TranscriptChaptersCenter()

    let transcriptRecapCenter = TranscriptRecapCenter() // same pattern for "Retry recap" runs

    /// Same pattern for a recording's Private toggle and Export runs.
    let recordingActionsCenter = RecordingActionsCenter()

    /// App-wide, single-slot registry for the Voices window: the owner's
    /// voice-labeling queue, confirm/dismiss/relabel transactions, and the
    /// automatic catch-up pass. Attached to the DB pool in
    /// `wireMeetingRecorderLoaders` (same wiring moment as the registry
    /// loader/writer below, which need the same pool).
    let voiceRegistryCenter = VoiceRegistryCenter()
    /// Embedded Claude Code terminals, one per project. No DB needed; closed
    /// on quit by `QuitCoordinator` (via `TrayAppDelegate`).
    let terminalCenter = TerminalCenter()
    /// The Workbench code viewer's symbol index, per workbench: survives
    /// navigation, released 5 minutes after its last view (spec §7).
    let codeIndexCenter = CodeIndexCenter()
    /// Open Quickly (⇧⇧, ⇧⌘O, ⇧⌘F) for the workbench page on screen.
    @ObservationIgnored private(set) lazy var openQuicklyCenter = OpenQuicklyCenter(codeIndex: codeIndexCenter)
    /// Go to definition (⌘-click, ⌃⌘J) and the Files pane's back/forward
    /// history (⌃⌘← / ⌃⌘→), per workbench.
    @ObservationIgnored private(set) lazy var codeNavigationCenter = CodeNavigationCenter(codeIndex: codeIndexCenter)
    /// Usages (⇧⌘U) and the Files pane's inspector, per workbench.
    let codeUsagesCenter: CodeUsagesCenter
    /// Code questions at the editor's selection (✦, ⌘I): the popover's
    /// question per workbench; its conversation lives in `embeddedChatCenter`.
    let codeQuestionCenter = CodeQuestionCenter()
    /// Hand to Claude Code (⌥⌘↩): the hand-off sheet's request per workbench.
    let codeHandoffCenter = CodeHandoffCenter()

    /// App-wide registry of in-flight/failed WhisperKit model-file prefetches,
    /// so download progress is visible (and retryable) from anywhere,
    /// independent of whether a recording is in progress.
    let transcriptionModelProvisioner = TranscriptionModelProvisioner(prefetchExtras: AppState.prefetchDiarizerModels)
    /// The Meetings goal's download ahead of use (`autoDownloadTranscriptionModel`).
    @ObservationIgnored private(set) lazy var transcriptionModelAutoDownloader = makeTranscriptionModelAutoDownloader()
    @ObservationIgnored var modelCatalogLaunchOverride: (@MainActor () async -> Void)? // tests: no CLI at launch
    @ObservationIgnored var consentCatalogReloadOverride: (@MainActor () async -> Bool)? // tests: the consent sheet's read

    /// The main chat's window state — survives tab switches. The chat itself
    /// runs in the daemon's engine (unified chat spec §6.2).
    private(set) var chatViewModel: ChatViewModel?
    private(set) var chatPanelModel: ChatPanelModel?
    /// The one connection to the engine (`chat.sock`), shared by the chat
    /// window, the ⌘/ panel and the quit's `chat_shutdown`.
    private(set) var chatClient: SocketChatClient?
    @ObservationIgnored var chatEnvironment = ChatEnvironment() // tests: the chats' client, clock and saved keys
    /// Re-reads the Inbox strip when a chat's state changes (`followChatForActionStrip`).
    @ObservationIgnored var chatActionStripWatch: Task<Void, Never>?
    /// Every main chat's running turn, from the engine's list (`followChatForActionStrip`): the Inbox strip's
    /// "the session still holds this call" for any chat, shown or not, Chat tab opened or not.
    var chatRunningTurns: [Int64: String] = [:]
    /// Settings → Profile → assistant connectors (#737); `AppState+Chat.swift`. Its copy is the registry's at each read.
    @ObservationIgnored private(set) lazy var assistantConnectors = makeAssistantConnectors()

    /// Calendar ViewModel — persists across tab switches.
    private(set) var calendarViewModel: CalendarViewModel?

    /// Briefings ViewModel — persists across tab switches so an in-flight
    /// "Generate" run (and its error) survives navigating away and back.
    private(set) var briefingViewModel: BriefingViewModel?

    /// Day Plan ViewModel — persists across tab switches.
    private(set) var dayPlanViewModel: DayPlanViewModel?

    /// Catch-Up ViewModel — persists across tab switches.
    private(set) var catchUpViewModel: CatchUpViewModel?

    /// Memory browser ViewModel — persists across tab switches.
    private(set) var memoryViewModel: MemoryViewModel?

    /// Ideas & Decisions registry ViewModel — persists across tab switches so
    /// filters and selection survive navigating away from and back to the tab.
    private(set) var ideasViewModel: IdeasViewModel?

    /// Tracks ViewModel the Inbox's track card reads — AppState-owned like
    /// `ideasViewModel`, so its state survives moving between cards.
    private(set) var tracksViewModel: TracksViewModel?

    /// A custom track card's Collecting toggle, instruction, scan and Stop
    /// watching (R4): through a bound track's watch recipe (C3), else C1's
    /// direct `tracks` writes. Shared by the Inbox view model and the card.
    private(set) var customTrackControls: (any CustomTrackControlling)?

    /// Secretary Profile ViewModel — persists across tab switches so an
    /// in-flight "Generate" style-sample run survives navigating away from
    /// and back to the Profile tab.
    private(set) var secretaryProfileViewModel: SecretaryProfileViewModel?

    /// Sidebar badge counts — created during initialize() before the splash hides,
    /// so badges are visible the moment the main UI appears.
    private(set) var sidebarCountsViewModel: SidebarCountsViewModel?

    /// Email Accounts ViewModel (multi-account IMAP/Outlook) — persists across
    /// tab switches so an in-flight connect (Outlook OAuth or IMAP add) survives
    /// navigating away from the Settings window. Gmail keeps its own separate
    /// single-account flow (`GoogleConnectFlow.shared`) and is not covered here.
    private(set) var emailAccountsViewModel: EmailAccountsViewModel?

    /// Calendar Accounts ViewModel (multi-account CalDAV/ICS) — persists across
    /// tab switches so an in-flight connect survives navigating away from the
    /// Settings window. Google Calendar keeps its own separate single-account
    /// flow (`GoogleConnectFlow.shared`) and is not covered here.
    private(set) var calendarAccountsViewModel: CalendarAccountsViewModel?

    /// The search in recordings of the Meetings tab: held here so its text and
    /// filters survive a tab switch.
    private(set) var recordingSearch: RecordingSearchModel?

    /// Google Accounts ViewModel (multi-account Calendar/Gmail): held here so an in-flight OAuth connect survives leaving Settings.
    var googleAccountsViewModel: GoogleAccountsViewModel? // a test may set it

    /// Slack Accounts ViewModel (multi-workspace) — persists across tab
    /// switches so an in-flight OAuth connect survives navigating away from the
    /// Settings window.
    private(set) var slackAccountsViewModel: SlackAccountsViewModel?

    /// Jira Accounts ViewModel (multi-site): held here so an in-flight OAuth connect survives leaving Settings.
    var jiraAccountsViewModel: JiraAccountsViewModel? // a test may set it
    /// Linear Accounts ViewModel — held here so an in-flight consent survives leaving Settings.
    var linearAccountsViewModel: LinearAccountsViewModel? // a test may set it

    /// Confluence spaces pickers (Connections → Jira), one per Jira account id —
    /// held here so a select/unselect or re-consent still running when the
    /// Settings pane goes away finishes and is visible on return.
    private(set) var confluenceSpacesViewModels: [Int64: ConfluenceSpacesViewModel] = [:]

    /// External Connections ("Quick Connections") ViewModel — persists across
    /// tab switches so an in-flight add/remove survives navigating away from
    /// the Settings window.
    private(set) var externalConnectionsViewModel: ExternalConnectionsViewModel?

    /// Reaction Dictionary ViewModel (Connections → Slack "Reaction commands"
    /// editor) — persists across tab switches like its sibling account VMs
    /// above.
    private(set) var reactionDictionaryViewModel: ReactionDictionaryViewModel?

    /// Dashboard action strip (pending agent-action proposals + due reminders)
    /// — persists across tab switches like its siblings above.
    private(set) var actionStripViewModel: ActionStripViewModel?
    /// The Inbox's ⋯ menus; a press outlives the screen.
    private(set) var inboxArtifactMenu: InboxArtifactMenuModel?

    /// Workbench tab (spec §6). Owned here so create/repair and the selection
    /// survive navigation.
    private(set) var workbenchesViewModel: WorkbenchesViewModel?
    /// Automations tab and its sidebar badge (spec §12.1). Owned here so a
    /// run, a dry run or a delete survives navigation; built with the
    /// sidebar on both paths that reveal it (launch, `completeOnboarding()`).
    private(set) var automationsViewModel: AutomationsViewModel?
    /// The Automations editor panel's drafts, saves and confirms; owned here
    /// so a save finishes after the panel goes away.
    private(set) var automationEditorCenter: AutomationEditorCenter?
    /// The template panels (spec A3) by template and scope; owned here so an
    /// install started in a panel finishes when the panel goes away.
    private(set) var automationTemplatePanels: AutomationTemplatePanels?
    /// Quick run's rows and finish watch (spec §12.7); built with `automationsViewModel`.
    private(set) var quickRunCenter: QuickRunCenter?
    /// Launches the sessions automation runs request (spec §13.1); built
    /// once with the Workbench wiring, polling while the feature is on.
    private(set) var automationSessionCenter: AutomationSessionCenter?
    /// Sends approved recipes to main and reads each one's git status.
    private(set) var automationPushCenter: AutomationPushCenter?
    @ObservationIgnored var ownerConfirmSocket = OwnerConfirmSocket.untried
    /// A "not pushed" click waiting for the model it opens.
    var pendingAutomationPush: AutomationPushTarget?
    /// The "Run Automation…" palette (⌃⌘R) is up.
    var isRunAutomationPaletteShown = false
    private(set) var automationKeys: LeaderHotKeyController? // the leader + key sequences (spec §3.2); nil without hotkeys
    var reportProblemModel: ReportProblemModel? // Help → Report a Problem…'s sheet (#1527); nil when closed
    /// The main window's link gate (`AllowedURLSchemes` + screen links); one instance across re-renders.
    @ObservationIgnored private(set) lazy var mainWindowOpenURL = AllowedURLSchemes.openURLAction { [weak self] url in
        self?.openNavLink(url)
    }
    /// Owner notifications for project activity; polls every 30 s.
    private(set) var workbenchNotificationCenter: WorkbenchNotificationCenter?
    /// Claude plan limits (menu bar text, tray rows, Usage tab); nil until the database is open.
    private(set) var planUsageCenter: PlanUsageCenter?
    var accountPurgeCenter: AccountPurgeCenter? // the account purge ledger (board #601): red lines, Home banner, notices
    @ObservationIgnored var localSentWatch: LocalSentWatch? // tells once per outage that ticked data goes to Claude or Codex
    let fileVault = FileVaultWatch() // `fdesetup status` at launch and on activation (#1769)
    var slackLiveStatusCenter: SlackLiveStatusCenter? // the Slack Live probe's verdicts (Connections → Slack)
    var slackConnectListener: SlackConnectListenerHost? // `slack connect serve` on 18551 (#1709); none under XCTest
    var slackConnectFlow: SlackConnectFlowModel? // the connect flow on that listener (link, code, MDM, Reconnect)
    var companyConnect: CompanyConnectFlowModel? // a company's link, code, Connect all / the rest, Re-login (#1887)
    /// The live workbench sessions' agent states (board #312), polled while a `claude` session runs, whatever tab is shown.
    private(set) var sessionAgentStateCenter: SessionAgentStateCenter?
    /// The Go hub over its control socket (heartbeat, view inputs, status; go hub plan 3 Task 14); none under XCTest.
    var hubCenter: HubCenter? // set by replaceHubCenter (AppState+MobileSettings)
    /// The one-time v1-host restart (go hub spec §8 p. 4b), made by `startHostRestart`; the
    /// adoption awaits its `waitUntilSettled()` (order: migrate → compact → restart → adoption).
    private(set) var hostRestart: HostRestartStep?
    /// Builds the hub center for a workbench state (a seam for tests).
    @ObservationIgnored var makeHubCenter: @MainActor ((any CLIRunnerProtocol)?) -> HubCenter? = { HubCenter.live(cli: $0) }
    /// Phone recordings on the Go hub (go hub plan 3 Task 17); set by
    /// `replaceHubCenter` through `replacePhoneRecordingQueue`.
    @ObservationIgnored var phoneRecordingQueue: PhoneRecordingQueue?
    /// "Keep this Mac awake for the iPhone" over the Go hub (Task 23).
    @ObservationIgnored var hubKeepAwake: HubKeepAwake?
    /// Every line the app types into a workbench session's prompt — an
    /// ask's answer, later the phone's input (mobile POC spec §6.6) — with
    /// one queue per session (PROJ-12).
    private(set) var sessionLineDelivery: SessionLineDelivery?
    /// The session rows' report lines and the shown session's full report
    /// (session report spec, Part 7), kept across navigation.
    private(set) var sessionReportCenter: SessionReportCenter?
    /// The spec review author loop (#1121): each finished round typed into
    /// the author's session, and the session rows' round line.
    private(set) var specReviewLoopCenter: SpecReviewLoopCenter?
    /// The spec review Discuss threads' app-lifetime half (spec 2026-11-08
    /// §3): open threads, questions to the author and their follow-ups.
    private(set) var specReviewThreadCenter: SpecReviewThreadCenter?
    /// The Analytics pane's `agents report` runs and Turn On (#298), and its coach (#1120).
    private(set) var agentAnalyticsCenter: AgentAnalyticsCenter?
    private(set) var coachCenter: CoachCenter?
    /// Watchman: arming, Project setup and the Inbox's journal entry (the morning journal) (#1823, #2730); tests set their own.
    var watchmanCenter: WatchmanCenter?
    var watchmanJournal: WatchmanJournalViewModel?
    /// Which workbench session the owner is in (owner asks v2, Part 2),
    /// written for Go's Stop guard and read by the chat question escalation.
    private(set) var ownerPresenceCenter: OwnerPresenceCenter?
    /// Raises an unanswered Chat question into an owner ask (owner asks v2,
    /// Part 5); nil without a CLI runner.
    private(set) var chatQuestionEscalator: ChatQuestionEscalator?
    /// Whether a main window is the key window (Settings, a sheet's window
    /// and the Open Quickly panel are not); seamed for tests.
    @ObservationIgnored var mainWindowIsKey: @MainActor () -> Bool = {
        NSApp?.windows.contains { TrayAppDelegate.isMainWindow($0) && $0.isKeyWindow } ?? false
    }
    /// Set by `navigateToWorkbench`; `WorkbenchesView` consumes and clears it.
    var pendingWorkbenchRoute: WorkbenchRoute?

    /// Where Mobile's Desktop-side settings live (the keep-awake switch, the
    /// pre-hand-over toggle the Go hub takes once); tests pass a throwaway suite.
    @ObservationIgnored var mobileSyncDefaults: UserDefaults = .standard
    var hubAdoption: HubAdoptionDriver? // Mobile's hand-over to the Go hub (`startHubAdoption`)
    @ObservationIgnored var hubAdoptionDeps: HubAdoptionDeps? // the hand-over's runner and keys; nil: the live ones
    /// The hub's Desktop events' AppKit side, seamed for tests: whether the
    /// app is in front, the PROJ-16 typing notice, and the main window
    /// brought forward (`bringWorkbenchForward`).
    @ObservationIgnored var appIsActive: @MainActor () -> Bool = { NSApp?.isActive == true }
    @ObservationIgnored var postTypingRequestNotice: @MainActor (_ deviceID: String, _ name: String) -> Void = {
        NotificationService.shared.sendMobileTypingRequestNotification(deviceID: $0, name: $1)
    }
    @ObservationIgnored var frontMainWindow: @MainActor (AppState) -> Void = { $0.frontLiveMainWindow() }

    /// Whether the user has completed onboarding (profile exists and onboarding_done == true).
    var profileComplete: Bool = true

    /// Set to navigate to a specific digest from anywhere in the app.
    var pendingDigestID: Int?

    /// Set to navigate to a specific decisions-ledger entry from anywhere in
    /// the app. Lands on the same `.digests` destination as `pendingDigestID`
    /// — the Decisions segment lives inside `DigestListView`, not its own
    /// sidebar tab.
    var pendingDecisionID: Int?

    /// Set to navigate to a specific target from anywhere in the app.
    var pendingTargetID: Int?

    /// Set to open a specific calendar event from anywhere in the app;
    /// `CalendarEventsView` consumes and clears it.
    var pendingCalendarEventID: String?
    var calendarPresence: CalendarPresence = .checking // As `CalendarEventsView` last saw it; only it writes.

    /// Set to focus a specific person card from anywhere in the app.
    var pendingPersonUserID: String?

    /// Watches for new digests and sends notifications.
    var digestWatcher: DigestWatcher?

    /// Drives all meeting-reminder surfaces: the pre-meeting push, the
    /// stop-recording push, and the global countdown banner. Created with the
    /// DB (not gated on notification permission — the in-app banner needs
    /// none; the pushes silently no-op without it).
    var meetingReminderCenter: MeetingReminderCenter?

    /// Manages app updates from GitHub Releases.
    let updateService = UpdateService()

    /// Desktop-side manager for the Settings → Features panel. Unlike the
    /// DB-gated ViewModels built in `initFeatureViewModels`, it has no DB
    /// dependency at all (it is backed entirely by the `watchtower features`
    /// CLI), so it can live as a plain, always-constructed `let` here and
    /// load independently of the DB-open Task in `initialize()`.
    let featureManager: FeatureManagerService

    /// `workbenchDefaults` backs the workbench page's own state (layouts,
    /// panel, inspector) — tests pass an isolated suite.
    @ObservationIgnored let workbenchDefaults: UserDefaults
    /// Where each kept chat was left, one store per workspace (`readingPlaceStore`).
    @ObservationIgnored let readingPlaces: ChatReadingPlaceStores

    /// `db migrate` (`DatabaseManager.runCLIMigrations`).
    @ObservationIgnored let migrateDatabase: @Sendable () -> Void
    /// Opens the workspace database; `migrateDatabase` runs first.
    @ObservationIgnored let openDatabase: @Sendable () throws -> DatabaseManager

    /// The launch's compaction step between the migration and the open (#850).
    let databaseCompaction: DatabaseCompactionStep
    var databaseCompactionInProgress: Bool { databaseCompaction.isRunning }

    /// The launch's one-time encryption step between the migration and
    /// compaction (db encryption spec §6.1). A re-run of the launch's steps
    /// (Try Again) gets a fresh one from `makeDatabaseEncryption`
    /// (`renewDatabaseEncryption`).
    var databaseEncryption: DatabaseEncryptionStep
    @ObservationIgnored let makeDatabaseEncryption: @MainActor () -> DatabaseEncryptionStep
    var databaseEncryptionInProgress: Bool { databaseEncryption.isRunning }
    /// An encryption step replaced by Try Again's had stopped the daemon
    /// (`restoreDaemonStoppedForCompaction`).
    @ObservationIgnored var earlierEncryptionStoppedDaemon = false
    /// The key screen's Restore Unencrypted Copy… (spec §6.3.1, R13): owned
    /// here, so a restore that is running survives the screen.
    let databaseRestore: DatabaseRestoreCenter
    /// The done notice after the encryption and its plaintext backups (spec
    /// §6.5): owned here, so the notice and a running delete outlive the view.
    let encryptionDone: EncryptionDoneCenter

    /// A quit landed before or during the launch's encryption or compaction
    /// step: the launch skips what is left of them and starts no daemon
    /// (`terminateLaunchDatabaseStepsForQuit`).
    @ObservationIgnored var quitDuringLaunchDatabaseSteps = false
    /// The launch's migrate → encrypt → compact → open steps run
    /// (`daemonStartBlocked`).
    @ObservationIgnored var launchDatabaseStepsRunning = false
    /// A restart the launch's database steps refused (`restoreDaemonStoppedForCompaction`).
    @ObservationIgnored var deferredRestartDuringLaunch = false
    /// Quit or the data wipe is ending the chat and stopping the daemon:
    /// every daemon start is refused (`shutdownChat(forGood:)`).
    @ObservationIgnored var stoppingForGood = false

    /// The key screen (spec §8; AppState+DatabaseKey.swift): the failure (it
    /// blocks onboarding and every daemon start), the open it came from, a
    /// running action, Start fresh's refusal, the recovery file and sheet (and Settings → System → Database's center); the CLI and Sync Now are seams.
    var databaseKeyFailure: DatabaseKeyFailure?
    var databaseKeyRecovery = DatabaseKeyRecovery()
    /// The sidecar's key id when a re-run of onboarding started (nil with no
    /// sidecar, and for a first run): its finish records only another key
    /// (AppState+RecoveryPhraseCard.swift).
    @ObservationIgnored var onboardingStartKeyID: String?
    @ObservationIgnored var databaseKeyFailureSource = DatabaseKeyFailureSource.launch
    var isDatabaseKeyActionRunning = false
    var startFreshError: String?
    @ObservationIgnored var startFreshRunner: @MainActor () -> (any CLIRunnerProtocol)? = { ProcessCLIRunner.makeDefault() }
    @ObservationIgnored lazy var traySyncNow: @MainActor () async -> Void = { [daemonManager] in await daemonManager.syncNow() }

    /// Test seams for the two steps of finishing onboarding that spawn CLI
    /// children or ask macOS for permissions; nil runs the real thing
    /// (`daemonManager`, `wireAppDatabase`'s body).
    @ObservationIgnored var daemonControlOverride: (any DaemonControl)?
    /// The tower client the screens share (`AppState+Tower`); tests set their own. The Mac's load and the Inbox setup have their own.
    @ObservationIgnored lazy var towerClient: TowerClient = makeTowerClient()
    @ObservationIgnored lazy var macLoad = makeMacLoadModel() // AppState+MacLoad: Usage → This Mac and the tray line
    @ObservationIgnored lazy var notificationsViewModel = makeNotificationsViewModel() // AppState+Tower
    /// The owner's pause, from `tower.hello` or the last Pause/Resume (the tray).
    var syncPaused = false
    /// Why the last Pause/Resume did not go through; the tray shows it.
    var syncPauseError: String?
    /// The tower's queued daemon start; a second Retry waits for it.
    @ObservationIgnored var towerDaemonStart: Task<Void, Never>?
    @ObservationIgnored var wireAppDatabaseOverride: ((DatabaseManager) -> Void)?
    @ObservationIgnored var automationsRunnerOverride: (any CLIRunnerProtocol)? // tests: Automations' CLI
    /// `shutdownChat()`'s CLI fallback; tests record it instead.
    @ObservationIgnored var chatShutdownCLI: @MainActor () async -> Void = { await DaemonManager.chatShutdownBounded() }
    /// Test seam: the readiness inputs without the live config, workspace directory and stamps.
    @ObservationIgnored var readinessEnvironmentOverride: (any ReadinessEnvironment)?
    /// Test seams: Home's inputs, and the suite its Getting ready memory lives in.
    @ObservationIgnored var homeEnvironmentOverride: (any HomeEnvironment)?
    @ObservationIgnored var homeDefaultsOverride: UserDefaults?
    /// Test seam: the database path the encryption and compaction steps
    /// check (no live config).
    @ObservationIgnored var launchStepsDBPathOverride: (() throws -> String)?
    /// Test seam: the CLI a custom track's activity applies actions through
    /// (design shots have no installed CLI); nil finds the installed one.
    @ObservationIgnored var trackActionRunnerOverride: (any CLIRunnerProtocol)?
    /// Test seam: finds the CLI Wipe LLM Data runs `watchtower db wipe-llm`
    /// with (the installed one; nil: none installed).
    @ObservationIgnored var findWipeLLMRunner: @MainActor () -> (any CLIRunnerProtocol)? = { ProcessCLIRunner.makeDefault() }

    /// `managedPolicyRead` reads the organization policy (design shots pass a
    /// fixture). `onboardingDefaults` backs the onboarding step and goals,
    /// `workbenchDefaults` the workbench page's state, `migrateDatabase` and
    /// `openDatabase` the database migration and open, `databaseCompaction`
    /// the launch's compaction step (nil: the real one), `databaseEncryption`
    /// makes its encryption step (nil: the real one), `databaseRestoreCLI`
    /// runs the key screen's restore (nil: the real CLI), `encryptionDoneCLI`
    /// the done notice's `db plaintext-copies` (nil: the real CLI; the
    /// notice's key lives in `onboardingDefaults`), `peopleRosterRun`
    /// the people load, `featureManager` the Feature Manager — tests pass
    /// isolated suites and fakes.
    init(
        onboardingDefaults: UserDefaults = .standard,
        workbenchDefaults: UserDefaults = .standard,
        migrateDatabase: @escaping @Sendable () -> Void = { DatabaseManager.runCLIMigrations() },
        openDatabase: @escaping @Sendable () throws -> DatabaseManager = { try DatabaseManager(path: DatabaseManager.resolveDBPath()) },
        databaseCompaction: DatabaseCompactionStep? = nil,
        databaseEncryption: (@MainActor () -> DatabaseEncryptionStep)? = nil,
        databaseRestoreCLI: (any DatabaseRestoreCLI)? = nil,
        encryptionDoneCLI: (any PlaintextCopiesCLI)? = nil,
        peopleRosterRun: @escaping PeopleRosterLoad.Run = PeopleRosterLoad.cliRun,
        featureManager: FeatureManagerService? = nil,
        onboardingGoals: OnboardingGoalsModel? = nil,
        managedPolicyRead: @escaping () -> [String: Any] = { ManagedPolicyReader.appRead() }
    ) {
        managedPolicy = ManagedPolicyCenter(read: managedPolicyRead)
        let features = featureManager ?? FeatureManagerService()
        self.featureManager = features
        onboarding = OnboardingStateMachineV2(defaults: onboardingDefaults)
        learnOnboardingFinishedAtLaunch = onboarding.currentStep == .complete
        self.workbenchDefaults = workbenchDefaults
        readingPlaces = ChatReadingPlaceStores(defaults: workbenchDefaults)
        codeUsagesCenter = CodeUsagesCenter(defaults: workbenchDefaults)
        self.onboardingGoals = onboardingGoals ?? .production(
            defaults: onboardingDefaults,
            featureManager: features
        ) { [managedPolicy] in managedPolicy.policy }
        peopleRoster = PeopleRosterLoad(run: peopleRosterRun)
        self.migrateDatabase = migrateDatabase
        self.openDatabase = openDatabase
        self.databaseCompaction = databaseCompaction ?? .production()
        let makeEncryption = databaseEncryption ?? { DatabaseEncryptionStep.production() }
        makeDatabaseEncryption = makeEncryption
        self.databaseEncryption = makeEncryption()
        databaseRestore = DatabaseRestoreCenter(cli: databaseRestoreCLI ?? ProcessEncryptionCLI()) {
            NSLog("[Watchtower] %@", $0)
        }
        encryptionDone = EncryptionDoneCenter(defaults: onboardingDefaults, cli: encryptionDoneCLI ?? ProcessEncryptionCLI())
        // A daemon that came up after all (a later poll, a Settings start)
        // takes the "did not start" banner with it.
        wireDaemonStartQueue()
        wireDatabaseCompaction()
        daemonManager.onRunningChanged = { [weak self] running in
            guard running else {
                self?.observedRoutingApplication?.daemonUnavailable()
                return
            }
            self?.daemonStartFailure = nil
            self?.clearRestartFailedTurnOnErrors()
        }
        // The Inbox badge counts the daemon's messages and briefing, which the
        // counts VM's observation never sees: a finished sync re-counts them
        // while the Inbox (whose own refresh does it) is off screen.
        daemonManager.onSyncFinished = { [weak self] in
            Task { await self?.sidebarCountsViewModel?.refresh() }
        }
    }

    /// Ensures the chat's client and view models exist, help's too (lazy, from
    /// the Chat tab, the ⌘/ panel, a help question or a link into a chat).
    func ensureChatViewModels() {
        guard let db = databaseManager, chatViewModel == nil else { return }
        let client: any ChatClient = chatEnvironment.client ?? ensureChatClient(db)
        let cvm = makeMainChatViewModel(db, client: client)
        let panel = ChatPanelModel(list: cvm.list, workspace: db.savedStateScope)
        Self.wireChat(cvm, panel: panel)
        cvm.onStartDaemon = { [weak self] in self?.startChatDaemon() }
        let help = makeHelpChatViewModel(db, client: client, beside: cvm)
        onboardingGoals.onProviderSwitched = { [weak cvm, weak help] provider in
            let id = AIProvider.fromConfig(provider).rawValue
            cvm?.routing.selectProvider(id)
            help?.routing.selectProvider(id)
        }
        chatViewModel = cvm
        chatPanelModel = panel
        cvm.start()
        help.start()
    }

    /// The engine's client for this workspace: `<workspace>/chat.sock` (or its
    /// short fallback), the stopped marker beside it, and the app's start
    /// chain for an outage (D11).
    @discardableResult
    func ensureChatClient(_ db: DatabaseManager) -> SocketChatClient {
        if let chatClient { return chatClient }
        let workspace = (db.dbPool.path as NSString).deletingLastPathComponent
        let client = SocketChatClient(
            socketPath: ChatSocketPaths.socketPath(workspace: workspace, tempDir: NSTemporaryDirectory()),
            markerPath: (workspace as NSString).appendingPathComponent(ChatReachabilityPolicy.stoppedMarkerName),
            startDaemon: { @MainActor [weak self] in self?.startDaemonFromBanner() },
            clock: SystemChatClientClock(),
            partKinds: Array(ChatPartRegistry.registered)
        )
        chatClient = client
        followChatForActionStrip(client)
        return client
    }

    /// Retry / Start on the chat's state line: the start chain, and the client
    /// tries at once.
    func startChatDaemon() {
        chatClient?.startDaemonNow()
    }

    private var isInitializing = false
    /// `initialize()`'s launch work and its daemon (re)start — held so tests
    /// can await them.
    @ObservationIgnored private(set) var launchTask: Task<Void, Never>?
    @ObservationIgnored private(set) var ensureDaemonTask: Task<Void, Never>?
    private var terminateObserver: NSObjectProtocol?

    /// Brief-run chat VMs need the open DB; wired once it opens rather than
    /// at construction (centers exist before the pool opens). Each run gets
    /// its own TargetsViewModel — the ad-hoc-VM precedent from
    /// CreateTargetSheet's promote path.
    private func wireTargetBriefCenter() {
        targetBriefCenter.wire { [weak self] target in
            guard let self, let manager = self.databaseManager else { return nil }
            return self.targetAssistantCenter.container(
                for: target,
                viewModel: TargetsViewModel(dbManager: manager, tower: screenTower),
                dbManager: manager
            )
        }
        targetBriefCenter.targetExists = { [weak self] id in
            guard let manager = self?.databaseManager else { return true }
            do {
                return try manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) } != nil
            } catch {
                // A failed read must not silently drop the owner's
                // brief — let it run and fail visibly if it must.
                return true
            }
        }
    }

    /// What a meeting-recorder save tells `voiceRegistryCenter`: NOT a full
    /// retro pass (spec §4.1 — a new meeting's freshly-minted auto samples
    /// are not one of retro's three triggers), just
    /// `refreshAfterSave`'s housekeeping. `func`, not `private func`, so
    /// `@testable` tests can call it directly instead of driving the full
    /// recorder pipeline for real just to bump `savedTick`.
    func handleMeetingRecorderSaved() async {
        await voiceRegistryCenter.refreshAfterSave()
    }

    /// One registry snapshot for a recording. The owner's people are those
    /// keyed by a `google_accounts` email — deliberately unfiltered by
    /// status (a revoked account does not change who owns the machine) and
    /// IMAP identities excluded (people are keyed by Calendar attendee
    /// emails; owner-reviewed 2026-08-08). `invited` is nil for ad-hoc
    /// recordings AND for an event whose identity set is empty (swept by
    /// retention, no human guests, undecodable attendees) — the stricter
    /// no-event threshold applies then, never an empty invite list that
    /// would demote every colleague to unsure.
    nonisolated static func loadVoiceRegistry(_ db: Database, eventID: String?) throws -> VoiceRegistrySnapshot {
        let people = Dictionary(uniqueKeysWithValues: try VoicePrintQueries.fetchAll(db).compactMap { person in
            person.id.map { ($0, person) }
        })
        let ownerEmails = Set(try GoogleAccountQueries.fetchAll(db).map { $0.email.lowercased() }.filter { !$0.isEmpty })
        let owners = Set(people.values.filter { VoicePrintQueries.isOwner($0, ownerEmails: ownerEmails) }.compactMap(\.id))
        var invited: Set<Int64>?
        if let eventID {
            if let event = try CalendarQueries.fetchEvent(db, id: eventID) {
                let identities = event.attendeesIncludingOrganizer
                if identities.isEmpty, event.parsedAttendees.isEmpty,
                   !event.attendees.isEmpty, event.attendees != "[]" {
                    // Absent-vs-undecodable: a corrupt attendees blob folds
                    // into the same no-event fallback as "no guests" — safe,
                    // but it must leave a trace.
                    print("[AppState] event \(eventID) has an undecodable attendees JSON, voice matching treats it as ad-hoc")
                }
                if !identities.isEmpty {
                    invited = try VoicePrintQueries.personIDs(db, matching: identities)
                }
            } else {
                // Delayed jobs (FIFO backlog, crash recovery, sidecar retry)
                // can outlive the ~24h event retention — the silent fall to
                // ad-hoc matching must not be indistinguishable from ad-hoc.
                print("[AppState] event \(eventID) not found, voice matching treats it as ad-hoc")
            }
        }
        return VoiceRegistrySnapshot(samples: try VoiceSampleQueries.fetchUsable(db), people: people,
                                     invited: invited, ownerPersonIDs: owners)
    }

    /// Once per process: initialize() re-runs on every retry
    /// (reinitializeAfterOnboarding), which must not stack observers.
    func installLifecycleHooks() {
        targetAssistantCenter.embeddedChats = embeddedChatCenter
        targetAssistantCenter.chatWrites = chatWrites
        startUIVisibility()
        if terminateObserver == nil {
            terminateObserver = NotificationCenter.default.addObserver(
                forName: NSApplication.willTerminateNotification,
                object: nil,
                queue: .main
            ) { [weak self] _ in
                MainActor.assumeIsolated {
                    // Embedded chats' replies were kept as `partial` in the quit's async
                    // phase (`finishAllAsPartialForQuit`, #670): their writes need awaiting.
                    // Edits in the code viewer not yet on disk are written now.
                    self?.workbenchesViewModel?.codeFiles.flushAll()
                    self?.readingPlaces.flushAll()
                    self?.stopCodeNavigationChildren()
                    // Onboarding's people load: its child gets SIGTERM; every connect assistant run ends (#2133).
                    self?.peopleRoster.stop(); self?.connectAssistant.closeAll()
                    // Best-effort: the removal may not finish before exit;
                    // the next launch removes what is left.
                    self?.sessionAgentStateCenter?.withdrawAllNotices()
                    // A session-probe child gets SIGTERM.
                    self?.sessionAgentStateCenter?.stop()
                    // A session-report child gets SIGTERM.
                    self?.sessionReportCenter?.stop()
                    self?.specReviewLoopCenter?.stop()
                    self?.specReviewThreadCenter?.stop()
                    // An agents report / enable / coach child gets SIGTERM.
                    self?.agentAnalyticsCenter?.stop(); self?.coachCenter?.stop()
                    // The owner is in no session once the app is gone.
                    self?.ownerPresenceCenter?.clearForQuit()
                    // An escalate-question child gets SIGTERM.
                    self?.chatQuestionEscalator?.stop()
                    // Sessions waiting in the Undo batch were deleted in the
                    // quit's async phase (PROJ-17, `QuitCoordinator`).
                    self?.stopHubCenterForQuit()
                    self?.automationsViewModel?.stop(); self?.automationSessionCenter?.stop(); self?.automationPushCenter?.stop()
                    self?.homeCenter.endReading(); self?.learnCenter.stop()
                    self?.readinessCenter.stop(); self?.modules.stop(); self?.localSentWatch?.stop(); NotificationRoutesStore.shared.stop()
                }
            }
        }
        if idleReleaseSweep == nil {
            idleReleaseSweep = Timer.scheduledTimer(withTimeInterval: 60, repeats: true) { [weak self] _ in
                MainActor.assumeIsolated {
                    self?.embeddedChatCenter.sweep()
                    self?.codeIndexCenter.releaseIdleIndexes()
                }
            }
        }
    }

    /// App quit: no `watchtower code …` child outlives the app — the index
    /// children, and the searches of Open Quickly, go to definition, Usages
    /// and "Where is it used?" (rulings R34, R45; each runs in a process
    /// group of its own).
    private func stopCodeNavigationChildren() {
        Self.stopCodeNavigationChildren(
            index: codeIndexCenter, openQuickly: openQuicklyCenter, navigation: codeNavigationCenter, usages: codeUsagesCenter,
            questions: codeQuestionCenter
        )
    }

    static func stopCodeNavigationChildren(
        index: CodeIndexCenter,
        openQuickly: OpenQuicklyCenter,
        navigation: CodeNavigationCenter,
        usages: CodeUsagesCenter,
        questions: CodeQuestionCenter
    ) {
        index.stopAll()
        openQuickly.stopOpenQuicklySearch()
        navigation.stopDefinitionSearches()
        usages.stopUsagesSearches()
        questions.stopQuestionSearches()
    }

    func initialize() {
        guard !isInitializing else { return }
        isInitializing = true
        isLoading = true
        Constants.prewarmResolvedEnvironment()
        // Before anything a key decides starts (the mobile hub, the pickers).
        startPolicyAndConsentRefresh()
        // Text older versions handed the CLI through temp files (now stdin).
        Task.detached(priority: .utility) {
            StaleTempSweep.run(in: FileManager.default.temporaryDirectory)
        }
        // A recording captured before a crash/relaunch is surfaced once the
        // pool opens (`wireMeetingRecorderLoaders`): its pending row lives in
        // the database.
        _ = DictationSession.shared // follows macOS dictation from launch, whoever starts it
        dictationMic.start()
        wireTranscriptionModelDownloads()
        installLifecycleHooks()
        launchTask = Task {
            await syncCLIBinaryStore()
            // Only now resolve the CLI path and start polling: before the sync
            // the store copy may still be the stale one, and DaemonManager
            // caches whatever path it first resolves.
            daemonManager.startPolling()
            loadModelCatalogAtLaunch()
            await openDatabaseAndStartDaemon()
            // Any launch that lands in onboarding (a fresh install, or one
            // relaunched before finishing it) may let the transcription
            // langset follow the Mac's languages; "Run setup again" from
            // Settings does not, it never goes through here. An install that
            // finished onboarding keeps the "ru,uk,en" default it has been
            // transcribing with. Whisper's codes: it is the default engine.
            if needsOnboarding {
                TranscriptionLangsetSeed.seedIfUntouched(.standard, supported: WhisperKitEngine.languageCodes)
            }
        }
        // Check for updates now and every UpdateService.checkInterval while
        // running (a no-op for builds without an update channel); each pass
        // first shows a new version's release notes once (What's New).
        updateService.startPeriodicChecks()
        // No DB dependency, so this does not wait on the DB-open Task above
        // (Settings → Features may be reached before that Task resolves).
        // Every successful service load (launch, post-apply, failure-path
        // reload) pushes the fresh disabled set into the visibility store
        // the sidebar/navigation/banner read.
        wireFeatureVisibility()
        Task { await featureManager.load() }
    }

    /// Sync the out-of-bundle CLI copy before anything spawns the CLI, so
    /// migrations, the daemon, and OAuth logins all run from the store,
    /// never from the (rebuild-overwritten) bundle binary.
    private func syncCLIBinaryStore() async {
        guard let bundled = Constants.bundledCLIBundlePath() else { return }
        // Bounded stop: this runs before the splash gives way to the UI, so an
        // unresponsive `sync stop` must not hang the launch forever.
        let outcome = await CLIBinaryStore.sync(bundle: bundled) {
            await DaemonManager.stopDaemonBounded()
        }
        if case .failed(let reason) = outcome {
            cliStoreError = reason
            // Honest about the consequence: the resolver rejects a store copy
            // that does not match the bundle, so the CLI runs from the bundle
            // for this launch — including the daemon.
            NSLog("CLIBinaryStore: sync failed (%@); the CLI runs from the app bundle this launch", reason)
        }
        // The OCR helper travels next to the CLI copy, validated on its own:
        // a failure here only means attachment OCR is unavailable to the
        // store CLI, never that the CLI itself is unusable — so it is logged,
        // not surfaced as cliStoreError.
        if case .failed(let reason) = CLIBinaryStore.syncOCRHelper(bundleHelper: Constants.bundledOCRHelperPath()) {
            NSLog("CLIBinaryStore: OCR helper sync failed (%@); attachment OCR is unavailable to the store CLI", reason)
        }
        // Prime the resolver's verdict off the main actor: the first resolution
        // digests both CLI bundles (35 MB executables each) and checks a
        // signature, and the next callers (DaemonManager, onboarding, view models) run on the main actor.
        let resolved = await Task.detached(priority: .userInitiated) { CLIBinaryStore.resolvedInstalledPath() }.value
        if resolved == nil, cliStoreError == nil {
            NSLog("CLIBinaryStore: the store copy did not verify (hash, signature, or a build without a Team ID); the CLI runs from the app bundle")
        }
    }

    @ObservationIgnored var onboardingDatabaseOpen: Task<OnboardingDatabaseOpenFailure?, Never>?

    /// The completion sequence is running: every step's Continue is off, so
    /// a second click cannot run it (or Goals' writes) again.
    private(set) var isFinishingOnboarding = false
    /// Why the last step exit failed (the database, the completion
    /// sequence); cleared on the next exit and on Back.
    private(set) var onboardingStepError: String?

    func clearOnboardingStepError() {
        onboardingStepError = nil
    }

    /// An onboarding open's failure on the step; none for a key failure.
    func showOnboardingOpenFailure(_ failure: OnboardingDatabaseOpenFailure) {
        onboardingStepError = failure.stepError
    }

    /// Moves past `step`: to the next step `route` runs — opening the
    /// database first when that is Connect, whose account sheets need it —
    /// or, when none is left, through `OnboardingCompletion.finish`, which
    /// writes `onboarding_done` (`OnboardingProfileWriter.later`).
    func leaveOnboardingStep(
        _ step: OnboardingV2Step,
        route: OnboardingRoute,
        onRetry: () -> Void
    ) async {
        // Finishing, or finished: a late click must not run it again.
        guard !isFinishingOnboarding, onboarding.currentStep != .complete else { return }
        onboardingStepError = nil
        let next = route.step(after: step)
        if next == .connect, let failure = await openDatabaseForOnboarding() {
            showOnboardingOpenFailure(failure)
            return
        }
        guard next == .complete else {
            onboarding.advance(route: route)
            return
        }
        isFinishingOnboarding = true
        defer { isFinishingOnboarding = false }
        let isRerun = isOnboardingRerun
        await OnboardingCompletion.finish(
            markOnboardingDone: {
                if let failure = await openDatabaseForOnboarding() {
                    showOnboardingOpenFailure(failure)
                    return false
                }
                guard let manager = databaseManager else { return false }
                do {
                    try await manager.dbPool.write { db in try OnboardingProfileWriter.later(db) }
                    return true
                } catch {
                    onboardingStepError = "Could not finish setup: \(error.localizedDescription)"
                    return false
                }
            },
            startDaemon: {
                // One daemon start (or restart) instead of one-shot CLI
                // generators racing its first cycle. In the background: a
                // restart may wait up to a minute for the old daemon to die,
                // and Continue must not. It starts only after the
                // onboarding_done write above.
                // A re-run that changed nothing needs no restart — only a
                // daemon, if none runs.
                bringUpDaemonInBackground(startOnly: isRerun && !rerunChangedSomething)
                // The sidebar reads the sources the steps just connected.
                await refreshConnectedSources()
            },
            completeOnboarding: {
                completeOnboarding()
                // Landing is for the first run; a re-run goes back to where
                // the owner was.
                if !isRerun { landOnHome() }
            },
            onRetry: onRetry
        )
    }

    /// Launch-time onboarding state: the DB's `onboarding_done` wins over a
    /// local step that is not complete (no UserDefaults — a new Mac, a wiped
    /// defaults domain — must not re-run onboarding on a finished install);
    /// then a resumed step the route now skips moves on. When nothing is
    /// left after it, it goes back to Goals instead: settling straight into
    /// `.complete` would skip the completion sequence (`onboarding_done`,
    /// the pipelines), which Goals' Continue then runs. `dbPool` is nil when
    /// the database could not be opened.
    func reconcileOnboarding(dbPool: DatabasePool?) async {
        // An unreadable profile skips onboarding for this launch only — not
        // persisted, so the next launch checks again.
        var skipThisLaunch = false
        if let dbPool, onboarding.currentStep != .complete {
            switch await checkProfileOnboarding(dbPool: dbPool) {
            case .done:
                onboarding.goTo(.complete)
                learnOnboardingFinishedAtLaunch = true
            case .unreadable: skipThisLaunch = true
            case .pending: break
            }
        }
        let route = onboardingRoute
        if onboarding.currentStep != .complete, route.skips(onboarding.currentStep),
           route.step(after: onboarding.currentStep) == .complete {
            onboarding.goTo(.purpose)
        }
        onboarding.settle(route: route)
        let needed = !skipThisLaunch && onboarding.currentStep != .complete
        // Before anything reads the saved goals (the model download, Learn).
        if !needed { onboardingGoals.adoptFinishedInstall() }
        needsOnboarding = needed
    }

    /// Settings' account changes (Add, Remove, re-login) while onboarding is
    /// on screen leave the daemon to its finish.
    var accountDaemonPolicy: DaemonRestartPolicy {
        needsOnboarding ? .deferred : .restart
    }

    /// Whether a Slack account is connected, for Goals' workspace init.
    /// Never the sidebar's fail-open value:
    /// with no database there is no account, whatever `connectedSources`
    /// says.
    var onboardingHasSlackAccount: Bool {
        databaseManager != nil && featureVisibility.connectedSources.slack
    }

    /// Every daemon start or restart the app makes runs on this queue
    /// (`enqueueDaemonStart`, AppState+DaemonStart.swift); tests get their own.
    @ObservationIgnored var daemonStartQueue = DaemonStartQueue.shared {
        didSet { wireDaemonStartQueue() }
    }
    /// How long the banner's Start waits for the daemon to show up, and how
    /// often it looks (a first start after an update runs migrations first).
    @ObservationIgnored var daemonStartWaitBound: Duration = .seconds(60)
    @ObservationIgnored var daemonStartPollInterval: Duration = .seconds(1)
    /// The banner Start's wait clock: its `now` and its sleep between polls;
    /// tests replace both with a clock that moves only when slept on.
    @ObservationIgnored var daemonStartWaitNow: () -> ContinuousClock.Instant = { ContinuousClock.now }
    @ObservationIgnored var daemonStartWaitSleep: (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    /// The banner's Start is waiting for the daemon (no second Start).
    var isStartingDaemon = false
    /// The down stretch (`DaemonManager.notRunningSince`) whose "isn't
    /// running" banner the owner dismissed.
    var stoppedBannerDismissedFor: Date?

    // MARK: - Features for a source connected from Settings

    /// What `refreshConnectedSources` last read; nil before the first read.
    @ObservationIgnored private var lastReadConnectedSources: ConnectedSources?
    /// The check a new source kicked off — held so tests can await it.
    @ObservationIgnored private(set) var featureSuggestionCheck: Task<Void, Never>?

    /// Features the goals of a just-connected source would turn on, off
    /// now, waiting for the owner's yes.
    private(set) var featureSuggestion: [FeatureInfo] = []
    private(set) var isApplyingFeatureSuggestion = false
    private(set) var featureSuggestionError: String?

    /// One of the Add account sheets is up: the feature suggestion waits for it.
    var isAddingAccount = false

    /// The offer shows over the main window once no Add account sheet (or welcome
    /// tour) is up; it closes only through its own buttons.
    var showsFeatureSuggestion: Bool {
        !featureSuggestion.isEmpty && !isAddingAccount && !isWelcomeTourShown
    }

    /// Waits for the account view models' own daemon restarts (an Add or
    /// Remove in Settings) still in flight.
    private func awaitAccountDaemonRestarts() async {
        await slackAccountsViewModel?.daemonRestartTask?.value
        await googleAccountsViewModel?.daemonRestartTask?.value
        await jiraAccountsViewModel?.daemonRestartTask?.value
        await linearAccountsViewModel?.daemonRestartTask?.value
    }

    static let featureChangesBusy = "Feature changes are being applied in Settings — try again"
    static let featureStagedInSettings =
        "This feature has an unsaved change in Settings → Features — apply or discard it first"
    static let anotherFeatureTurningOn = "Another feature is turning on — try again in a moment"

    /// Offered while an apply runs: merged once it is over.
    @ObservationIgnored private var deferredSuggestion: [FeatureInfo] = []

    private func suggestFeatures(for goals: [OnboardingGoal]) async {
        await featureManager.load()
        if let error = featureManager.loadError {
            print("[AppState] related features not offered, the feature list failed: \(error)")
            return
        }
        let features = featureManager.features
        let ids = SourceConnectPrompt.suggestedFeatureIDs(
            for: goals,
            disabled: featureManager.disabledFeatureIDs,
            registryOrder: features.map(\.id)
        )
        let suggested = features.filter { ids.contains($0.id) }
        guard !suggested.isEmpty else { return }
        if isApplyingFeatureSuggestion {
            deferredSuggestion = Self.union(deferredSuggestion, suggested)
            return
        }
        featureSuggestionError = nil
        featureSuggestion = Self.union(featureSuggestion, suggested)
    }

    private static func union(_ lhs: [FeatureInfo], _ rhs: [FeatureInfo]) -> [FeatureInfo] {
        lhs + rhs.filter { new in !lhs.contains { $0.id == new.id } }
    }

    /// Yes: enables the offered features right away (`features enable`,
    /// never through Settings → Features' staged changes) and restarts the
    /// daemon once. After a failed restart a retry finds them already on
    /// and only restarts.
    func acceptFeatureSuggestion() async {
        guard !featureSuggestion.isEmpty, !isApplyingFeatureSuggestion else { return }
        isApplyingFeatureSuggestion = true
        defer {
            isApplyingFeatureSuggestion = false
            featureSuggestion = Self.union(featureSuggestion, deferredSuggestion)
            deferredSuggestion = []
        }
        let ids = featureSuggestion.map(\.id)
        let daemon = daemonControl
        // The connect that raised the offer may still be restarting the
        // daemon itself: one restart at a time.
        await awaitAccountDaemonRestarts()
        // Skipped, not failed, during the compaction step: the launch's ensureDaemonRunning applies it.
        let result = await featureManager.enableNow(ids) { try await self.restartOnChain(daemon) }
        if result.busy {
            // Settings → Features is applying its own batch.
            featureSuggestionError = Self.featureChangesBusy
            return
        }
        let stillOff = Set(ids).intersection(featureManager.disabledFeatureIDs)
        if result.enabled.isEmpty, stillOff.isEmpty {
            // Everything is on already (a retry after a failed restart): the
            // daemon still has to pick it up.
            do {
                try await restartOnChain(daemon)
                featureManager.loadError = nil
            } catch {
                featureSuggestionError = error.localizedDescription
                return
            }
        } else if let error = featureManager.loadError {
            // An enable or the restart failed: the offer stays, its retry
            // enables what is still off and restarts.
            featureSuggestionError = error
            return
        }
        // What came on is done; what is still off stays offered.
        featureSuggestion.removeAll { ids.contains($0.id) && !stillOff.contains($0.id) }
        if !stillOff.isEmpty {
            // Off only through a change staged in Settings → Features (on
            // live, so `features enable` skips it), or nothing ran at all.
            featureSuggestionError = stillOff.contains { featureManager.pending[$0] == false }
                ? Self.featureStagedInSettings
                : Self.featureChangesBusy
            return
        }
        featureSuggestionError = nil
    }

    func declineFeatureSuggestion() {
        featureSuggestion = []
        featureSuggestionError = nil
    }

    /// The Slack, Google and Jira account ids when a re-run started: an
    /// account added or removed meanwhile (the Connect sheets defer the
    /// daemon restart to finish) counts as a change.
    @ObservationIgnored private var rerunAccountsAtStart: [Int] = []

    private var accountFingerprint: [Int] {
        (slackAccountsViewModel?.accounts.map(\.id) ?? []).sorted()
            + [-1] + (googleAccountsViewModel?.accounts.map(\.id) ?? []).sorted()
            + [-1] + (jiraAccountsViewModel?.accounts.map(\.id) ?? []).sorted()
            + [-1] + (linearAccountsViewModel?.accounts.map { Int($0.id) } ?? []).sorted()
    }

    /// The re-run wrote something the daemon must pick up.
    private var rerunChangedSomething: Bool {
        onboardingGoals.wroteChanges || accountFingerprint != rerunAccountsAtStart
    }

    var daemonControl: any DaemonControl { daemonControlOverride ?? daemonManager }

    /// Why the last Turn on from a tab's empty state didn't work, per feature
    /// id, so one tab's error never shows under another's Turn on; cleared
    /// by that feature's next success. `featureWasOn`: the enable went
    /// through and only the restart failed.
    private var emptyStateTurnOnErrors: [String: (message: String, featureWasOn: Bool)] = [:]
    /// The feature an empty-state Turn on is running for (one at a time).
    private(set) var turningOnFeatureID: String?
    var isTurningOnFromEmptyState: Bool { turningOnFeatureID != nil }

    /// An error recorded while the feature was off goes stale once it is
    /// turned on another way (Settings → Features); a failed restart stays
    /// until a retry succeeds.
    func emptyStateTurnOnError(for featureID: String) -> String? {
        guard let error = emptyStateTurnOnErrors[featureID] else { return nil }
        let nowOn = featureManager.features.contains { $0.id == featureID && $0.state != "disabled" }
        return error.featureWasOn || !nowOn ? error.message : nil
    }

    /// A later successful start or restart picked the feature up: drop its Try again.
    func clearRestartFailedTurnOnErrors() { emptyStateTurnOnErrors = emptyStateTurnOnErrors.filter { !$0.value.featureWasOn } }

    private func recordTurnOnError(_ featureID: String, _ message: String, featureWasOn: Bool = false) {
        emptyStateTurnOnErrors[featureID] = (message, featureWasOn)
    }

    /// Turn on from a tab's empty state: `features enable` right away (never
    /// Settings → Features' staged changes) and one daemon restart, as
    /// `acceptFeatureSuggestion` does. A retry after a failed restart finds
    /// the feature on and only restarts.
    func turnOnFeatureFromEmptyState(_ featureID: String) async {
        guard turningOnFeatureID == nil else {
            // Another tab's Turn on is running: say so under this one.
            recordTurnOnError(featureID, Self.anotherFeatureTurningOn)
            return
        }
        turningOnFeatureID = featureID
        defer { turningOnFeatureID = nil }
        let daemon = daemonControl
        await awaitAccountDaemonRestarts()
        // Skipped, not failed, during the compaction step: the launch's ensureDaemonRunning applies it.
        let result = await featureManager.enableNow([featureID]) { try await self.restartOnChain(daemon) }
        if result.busy {
            recordTurnOnError(featureID, Self.featureChangesBusy)
            return
        }
        if let error = featureManager.loadError {
            // enableNow reloaded the list: still disabled means the enable failed.
            recordTurnOnError(
                featureID, error, featureWasOn: !featureManager.disabledFeatureIDs.contains(featureID)
            )
            return
        }
        if result.enabled.isEmpty {
            if featureManager.disabledFeatureIDs.contains(featureID) {
                recordTurnOnError(
                    featureID,
                    featureManager.pending[featureID] == false ? Self.featureStagedInSettings : Self.featureChangesBusy
                )
                return
            }
            do {
                try await restartOnChain(daemon)
            } catch {
                recordTurnOnError(featureID, error.localizedDescription, featureWasOn: true)
                return
            }
        }
        emptyStateTurnOnErrors = emptyStateTurnOnErrors.filter { $0.key != featureID && !$0.value.featureWasOn }
    }

    /// Called when onboarding flow completes successfully.
    func completeOnboarding() {
        isOnboardingRerun = false
        onboarding.goTo(.complete)
        needsOnboarding = false
        profileComplete = true
        if let manager = databaseManager {
            wireAppDatabase(manager)
        }
        // The initialize() path skips sidebar counts while onboarding is pending, so build
        // them now — otherwise the first run shows all-zero badges (incl. Catch-Up) until restart.
        if sidebarCountsViewModel == nil, sidebarCountsSetup == nil, let pool = databaseManager?.dbPool {
            sidebarCountsSetup = Task {
                sidebarCountsViewModel = await startedSidebarCounts(pool)
                // A feature load that landed during `started` found no view model.
                sidebarCountsViewModel?.disabledFeatures = featureVisibility.disabledFeatureIDs
            }
        }
        if let pool = databaseManager?.dbPool {
            initAutomations(dbPool: pool)
        }
        // Sources onboarding connected (its account sheets may write through
        // the CLI without a VM reload) must reach the sidebar now — as a new
        // baseline: onboarding picked their features, so they raise no
        // related-features offer.
        lastReadConnectedSources = nil
        connectedSourcesRefresh = Task { await refreshConnectedSources() }
        // A re-run may have just added the Meetings goal.
        autoDownloadTranscriptionModel()
        recordRecoveryPhraseCardKey() // the key this onboarding minted (O7 (b))
    }

    /// Re-runs the full launch bootstrap after onboarding completes or is skipped,
    /// but only when the launch-time bootstrap left the app without a database —
    /// the one case where the DB, feature view models, and daemon are still
    /// unwired. When the app initialized normally (e.g. a Settings-triggered
    /// onboarding redo), everything is already wired and a re-run would only
    /// restart the daemon mid-cycle and stack a duplicate terminate observer.
    /// `initialize()` latches on `isInitializing` to keep window-reopen
    /// `onAppear` calls idempotent; this is the one legitimate re-entry point.
    func reinitializeAfterOnboarding() {
        guard databaseManager == nil else { return }
        isInitializing = false
        initialize()
    }

    /// Builds the Automations view model once and starts its poll (the
    /// sidebar badge reads it). Once: a second call (a setup re-run) keeps
    /// the in-flight runs and dry runs.
    /// The sidebar's badge counts, started over `pool` (the launch's step).
    func loadSidebarCounts(_ pool: DatabasePool) async {
        sidebarCountsViewModel = await startedSidebarCounts(pool)
    }

    func initAutomations(dbPool: DatabasePool) {
        guard automationsViewModel == nil else { return }
        let runner: any CLIRunnerProtocol = automationsRunnerOverride ?? ProcessCLIRunner.makeDefault() ?? UnresolvedCLIRunner()
        let cli = AutomationsCLI(runner: runner)
        let notifier = AutomationRunNotifier()
        let watch = AutomationFailureWatch(defaults: .standard, workspace: dbPool.path, notifier: notifier)
        let looking = { NSApp.isActive && NSApp.keyWindow?.isVisible == true }
        let vm = AutomationsViewModel(dbPool: dbPool, cli: cli, failureWatch: watch, isOwnerLooking: looking)
        // Daemon-written inbox outputs never fire the counts VM's observation; resolved at call time.
        vm.onInboxOutputCountChanged = { [weak self] in Task { await self?.sidebarCountsViewModel?.refresh() } }
        vm.launcher = AutomationRunLauncher(cli: cli, presenter: AutomationStartFormPanel())
        automationKeys = makeAutomationKeys(vm, dbPool: dbPool) // before start: its first read prunes
        vm.start()
        automationsViewModel = vm
        let quickRun = QuickRunCenter(dbPool: dbPool, viewModel: vm, notifier: notifier)
        quickRun.showAutomationsTab = { [weak self] in self?.navigateToAutomations() }
        quickRunCenter = quickRun
        let editorCenter = AutomationEditorCenter(
            cli: cli,
            grants: { id in try await dbPool.read { db in try AutomationQueries.fetchGrants(db, automationID: id) } },
            refresh: { [weak vm] id in
                vm?.refresh()
                await vm?.loadDetail(id)
            }, launcher: vm.launcher // the one start-form gate, shared with quick run and the tab
        )
        // A new draft the editor holds is a list row, cached draft rows or not.
        vm.openNewDrafts = { [weak editorCenter] in editorCenter?.openNewDraftNames ?? [:] }
        vm.embeddedChats = embeddedChatCenter
        vm.chatWrites = chatWrites
        vm.discardEditorDraft = { [weak editorCenter] in editorCenter?.discard($0) }
        wireInboxRoute(vm)
        automationEditorCenter = editorCenter
        automationTemplatePanels = makeTemplatePanels(vm: vm, cli: cli)
        automationPushCenter = makeAutomationPushCenter(dbPool: dbPool)
        automationPushCenter?.setOnScreen(uiVisibility.isOnScreen)
        syncAutomationPushCenter()
        deliverAutomationPush()
    }

    /// The onboarding on screen was started from Settings: it can be
    /// cancelled back to the main window.
    private(set) var isOnboardingRerun = false
    /// Why the last "Run setup again" did not start, for both of its
    /// buttons (Settings → Profile's line, the chat's alert).
    private(set) var rerunError: String?
    /// The re-run is reading the features and config.
    private(set) var isPreparingRerun = false

    func clearRerunError() {
        rerunError = nil
    }

    /// "Run setup again" (Settings → Profile, the chat's profile button):
    /// reads what is in effect now — the feature set from the Feature
    /// Manager, the assistant language from the config — and starts the
    /// flow from it. Returns the failure to show instead of starting with a
    /// guess (a reverted feature, the macOS language over the configured
    /// one).
    func rerunOnboarding(readConfig: @MainActor () -> ConfigService = { ConfigService() }) async {
        guard !needsOnboarding, !isPreparingRerun else { return }
        isPreparingRerun = true
        defer { isPreparingRerun = false }
        rerunError = nil
        await featureManager.load()
        if let error = featureManager.loadError {
            rerunError = "Could not read the features: \(error)"
            return
        }
        let config = readConfig()
        if let error = config.parseError {
            rerunError = "Could not read the config: \(error)"
            return
        }
        let enabled = Set(featureManager.features.filter { $0.state == "enabled" }.map(\.id))
        startOnboarding(enabledFeatureIDs: enabled, configuredLanguage: config.digestLanguage)
    }

    /// Re-triggers the onboarding flow back at Goals, seeded from
    /// `enabledFeatureIDs` and `configuredLanguage` (absent: English, what
    /// the pipelines use). Nothing is written until a step's Continue.
    func startOnboarding(enabledFeatureIDs: Set<String>, configuredLanguage: String?) {
        let language = configuredLanguage?.trimmingCharacters(in: .whitespaces) ?? ""
        onboarding.reset()
        onboardingGoals.seedForRerun(
            enabledFeatureIDs: enabledFeatureIDs,
            language: language.isEmpty ? AssistantLanguageCatalog.fallbackName : language
        )
        onboardingStepError = nil
        isOnboardingRerun = true
        rerunAccountsAtStart = accountFingerprint
        rememberOnboardingStartKey()
        needsOnboarding = true
        profileComplete = false
    }

    /// Cancel on a re-run: back to the main window, nothing more written.
    /// What a step's Continue already wrote stays and reaches the daemon (a
    /// restart in the background).
    func cancelOnboardingRerun() {
        guard isOnboardingRerun, !isFinishingOnboarding, !onboardingGoals.isContinuing else { return }
        if rerunChangedSomething {
            bringUpDaemonInBackground(startOnly: false)
        }
        isOnboardingRerun = false
        onboardingStartKeyID = nil
        onboarding.goTo(.complete)
        onboardingStepError = nil
        needsOnboarding = false
        profileComplete = true
    }

    /// Wipe all LLM-generated data, stop the daemon, and start it again to
    /// rebuild them: its stamps go too, so the first cycle regenerates
    /// people cards and the briefing at once instead of on their cadence.
    /// A failed restart is thrown for the Settings error line.
    func resetLLMData(workspaceDir: String? = Constants.activeWorkspaceDir()) async throws {
        guard databaseManager != nil else { return }
        let daemon = daemonControl
        let runner = findWipeLLMRunner()
        // One item on the start queue: no other start lands mid-wipe.
        let failure = await enqueueDaemonStart { () -> (any Error)? in
            await Self.stopWipeRestart(daemon: daemon, runner: runner, workspaceDir: workspaceDir)
        }.value
        if let failure { throw failure }
        daemonStartQueue.succeeded()
    }

    /// The wipe is Go's (`watchtower db wipe-llm`, #1170 Task 12): the
    /// Desktop deletes none of the tables Go owns itself. It runs while the
    /// daemon is stopped, so nothing writes meanwhile; a missing CLI wipes
    /// nothing and is reported after the restart.
    private static func stopWipeRestart(
        daemon: any DaemonControl, runner: (any CLIRunnerProtocol)?, workspaceDir: String?
    ) async -> (any Error)? {
        // 1. Stop the daemon so nothing writes while the tables are wiped —
        // only once its process is really gone (a timeout wipes nothing).
        if daemon.daemonIsRunning() {
            await daemon.stopDaemonNow()
        }
        var failure: Error?
        do {
            try await daemon.waitUntilStopped()
            // 2. Wipe LLM-generated tables and the daemon's stamps.
            guard let runner else { throw CLIRunnerError.binaryNotFound }
            _ = try await runner.run(args: ["db", "wipe-llm"])
            if let workspaceDir {
                try DaemonStampFiles.clear(in: workspaceDir)
            }
        } catch {
            failure = error
        }

        // 3. Restart — also after a failure above, so the reset never leaves
        // the app without a daemon; the first error is what is reported.
        do {
            try await daemon.restartWaiting()
        } catch {
            failure = failure ?? error
        }
        return failure
    }

    /// Ensure the daemon is running against the current CLI binary. If an old instance is already running (e.g. from a
    /// stale dev rebuild), stop it first, then start a fresh one. Paired with the QuitCoordinator daemon stop on app
    /// terminate so UI quit/launch cycles the daemon lifecycle. On the one start chain.
    /// `noSync` starts it with `--no-sync` (before onboarding finishes).
    func ensureDaemonRunning(noSync: Bool = false) {
        let daemon = daemonControl
        let manager = daemonManager
        let item = enqueueDaemonStart {
            guard !self.daemonStartBlocked("ensureDaemonRunning") else { return } // queued before the step, run in it
            manager.resolvePathIfNeeded()
            if daemon.daemonIsRunning() {
                await daemon.stopDaemonNow()
                try? await Task.sleep(for: .milliseconds(500))
            }
            let oldStillRunning = daemon.daemonIsRunning()
            if await daemon.startDetached(noSync: noSync) {
                await self.waitForStartedDaemon(daemon)
                self.daemonStartQueue.succeeded()
            } else if oldStillRunning, daemon.daemonIsRunning() {
                // The old daemon is still there (still exiting, or it did not stop): the new one never came up. Retry restarts it.
                self.daemonStartFailure = Self.daemonOldStillRunningText(manager.errorMessage)
            } else {
                self.startRefused(daemon)
            }
        }
        ensureDaemonTask = Task { _ = await item.value }
    }

    @ObservationIgnored private var appDatabaseWired = false

    /// Mirrors Go's `DefaultInitialHistDays`.
    static let defaultInitialHistoryDays = 2

    /// The rest of the database wiring, once per process: on launch when no
    /// onboarding is pending, else at its completion.
    func wireAppDatabase(_ manager: DatabaseManager) {
        guard !appDatabaseWired else { return }
        appDatabaseWired = true
        if let override = wireAppDatabaseOverride {
            override(manager)
            return
        }
        embeddedChats.chatWrites = chatWrites
        embeddedChats.dbPool = manager.dbPool
        wireMeetingRecorderLoaders(dbPool: manager.dbPool)
        wireTargetBriefCenter()
        loadCustomEmoji(from: manager)
        initFeatureViewModels(manager: manager)
    }

    /// Builds every feature ViewModel and starts their sync-tolerant polling, once the DB is open
    /// and splash hands off to the main UI. Out of `initialize()` for the lint limit.
    private func initFeatureViewModels(manager: DatabaseManager) {
        startNotificationRoutes(dbPool: manager.dbPool) // before every center that posts
        initCalendar(dbPool: manager.dbPool)
        initDayPlan(dbPool: manager.dbPool)
        initCatchUp(dbPool: manager.dbPool)
        initMemory(dbPool: manager.dbPool)
        initIdeas(dbManager: manager)
        initTracks(dbManager: manager)
        initBriefings(dbManager: manager)
        initSecretaryProfile(dbManager: manager)
        initExternalConnections(dbPool: manager.dbPool)
        initReactionDictionary(dbPool: manager.dbPool)
        initActionStrip(dbPool: manager.dbPool, readsFromTower: true)
        startHostServices(dbPool: manager.dbPool) // before the workbenches: their reattach waits for it
        initWorkbenches(dbPool: manager.dbPool)
        if let vm = workbenchesViewModel { replaceAgentAnalytics(cliRunner: ProcessCLIRunner.makeDefault(), workbenches: vm) }
        applyUIVisibility(uiVisibility.isOnScreen)
        initPlanUsage(dbPool: manager.dbPool, cliRunner: ProcessCLIRunner.makeDefault())
        if watchmanCenter == nil { watchmanCenter = WatchmanCenter(runner: ProcessCLIRunner.makeDefault() ?? UnresolvedCLIRunner()) }
        workbenchesViewModel?.watchman = watchmanCenter
        wireWatchmanSheets(dbPool: manager.dbPool)
        watchmanJournal = makeWatchmanJournal(pool: manager.dbPool)
        initAccountPurges(dbPool: manager.dbPool, cliRunner: ProcessCLIRunner.makeDefault())
        initSlackLive(dbPool: manager.dbPool, cliRunner: ProcessCLIRunner.makeDefault())
        startDigestWatcher(dbPool: manager.dbPool)
        startMeetingReminders(dbPool: manager.dbPool); initLocalSentWatch(dbPool: manager.dbPool); readLocalModelSetup()
        startWarmEnginePolicy(dbPool: manager.dbPool)
        startModules(pool: manager.dbPool) // before readiness: its first read marks the first outputs
        readinessCenter.start(pool: manager.dbPool)
        homeCenter.beginReading(pool: manager.dbPool)
        startLearn(pool: manager.dbPool)
        // The engine's client from launch, so the quit's `chat_shutdown` has a
        // connection even before the Chat tab was ever opened.
        ensureChatClient(manager)
    }

    /// Not marked `private` (the `initIdeas` precedent) so XCTest can mount the Calendar
    /// tab on a test pool (`HomeLinkTests`) with its own `defaults` (the reconnect popup).
    func initCalendar(dbPool: DatabasePool, defaults: UserDefaults = .standard) {
        calendarViewModel = CalendarViewModel(dbPool: dbPool, defaults: defaults)
    }

    func initDayPlan(dbPool: DatabasePool, runner: (any CLIRunnerProtocol)? = nil) {
        guard let runner = runner ?? ProcessCLIRunner.makeDefault() else { return }
        dayPlanViewModel = DayPlanViewModel(databasePool: dbPool, cliRunner: runner, tower: screenTower)
    }

    private func initCatchUp(dbPool: DatabasePool) {
        let vm = CatchUpViewModel(dbPool: dbPool, tower: screenTower)
        // Catch-Up builds recaps in a CLI child process, whose writes the sidebar's
        // ValueObservation cannot see, so the badge is refreshed explicitly once a
        // run (or an acknowledge) has finished. The counts VM is resolved at call
        // time, not captured: with onboarding pending it is built later still.
        vm.onRecapsChanged = { [weak self] in
            await self?.sidebarCountsViewModel?.refresh()
        }
        catchUpViewModel = vm
    }

    private func initMemory(dbPool: DatabasePool) {
        memoryViewModel = MemoryViewModel(dbPool: dbPool)
    }

    /// Not marked `private` (mirrors `initSecretaryProfile` below), leaving the
    /// same XCTest entry point open for `ideasViewModel`. The Inbox's idea
    /// pane uses only its actions (the list is the tower feed's), so it
    /// observes and polls nothing.
    func initIdeas(dbManager: DatabaseManager) {
        ideasViewModel = IdeasViewModel(dbManager: dbManager, tower: screenTower)
    }

    /// The Inbox's track pane uses its actions and its Slack links and
    /// names, read once here (the list is the tower feed's); a write
    /// through it reads them again.
    func initTracks(dbManager: DatabaseManager) {
        let vm = TracksViewModel(dbManager: dbManager, tower: screenTower)
        vm.load()
        tracksViewModel = vm
    }

    /// Not marked `private` (the `initSecretaryProfile` precedent) so XCTest can
    /// prove `briefingViewModel` identity — and its in-flight generate state —
    /// persists across tab switches (`BriefingViewModelTests`).
    func initBriefings(
        dbManager: DatabaseManager,
        cliRunner: (any CLIRunnerProtocol)? = ProcessCLIRunner.makeDefault()
    ) {
        briefingViewModel = BriefingViewModel(dbManager: dbManager, cliRunner: cliRunner)
    }

    /// Not marked `private` (unlike most of its siblings above) so XCTest can call it
    /// directly via `@testable import` to prove `secretaryProfileViewModel` identity
    /// persists across accesses, without going through the real-filesystem/CLI-subprocess
    /// machinery in `initialize()` (`SecretaryProfileViewModelTests`).
    func initSecretaryProfile(dbManager: DatabaseManager) {
        secretaryProfileViewModel = SecretaryProfileViewModel(dbManager: dbManager)
    }

    func initEmailAccounts(dbPool: DatabasePool) {
        let vm = EmailAccountsViewModel(dbPool: dbPool)
        vm.onAccountsChanged = { [weak self] in await self?.accountsChanged() }
        vm.refresh()
        emailAccountsViewModel = vm
    }

    func initCalendarAccounts(dbPool: DatabasePool) {
        let vm = CalendarAccountsViewModel(dbPool: dbPool)
        vm.onAccountsChanged = { [weak self] in try await self?.readConnectedSources() }
        vm.refresh()
        calendarAccountsViewModel = vm
        // Autoupdating: the day filters follow the Mac's time zone while the app runs.
        recordingSearch = RecordingSearchModel(readers: .live(dbPool), calendar: .autoupdatingCurrent)
    }

    func initSlackAccounts(dbPool: DatabasePool, cliPath: @escaping () -> String? = AppState.slackCLIPath) {
        let vm = SlackAccountsViewModel(dbPool: dbPool, cliPath: cliPath, readsAccountFlags: !Self.runsUnderXCTest)
        vm.onAccountsChanged = { [weak self, weak vm] in
            if let vm { self?.slackAccountsDidChange(vm.accounts) }
            await self?.accountsChanged()
        }
        vm.refresh()
        slackAccountsViewModel = vm
    }

    /// The active Slack accounts at the last refresh; nil before the first.
    @ObservationIgnored private var knownSlackAccountIDs: Set<Int>?

    /// A Slack account that appeared during onboarding starts the people
    /// load — however its Add sheet was left (closed mid-sign-in, the
    /// connect finishing afterwards, included). The first refresh records
    /// what is already there, and during onboarding an account already
    /// connected (a relaunch mid-onboarding) resumes the load.
    func slackAccountsDidChange(_ accounts: [SlackAccount]) {
        let active = accounts.filter { !$0.isGone }.map(\.id)
        defer { knownSlackAccountIDs = Set(active) }
        guard let known = knownSlackAccountIDs else {
            if needsOnboarding { resumePeopleRosterIfNeeded() }
            return
        }
        guard needsOnboarding,
              let added = OnboardingConnectPlan.newlyConnected(before: known, after: active) else { return }
        peopleRoster.start(accountID: added)
    }

    /// Connect on a relaunch: the load did not survive the quit, so an
    /// already connected Slack account starts it once.
    func resumePeopleRosterIfNeeded() {
        guard peopleRoster.state == .idle,
              let account = slackAccountsViewModel?.accounts.first(where: { !$0.isGone }) else { return }
        peopleRoster.start(accountID: account.id)
    }

    func initJiraAccounts(dbPool: DatabasePool) {
        let vm = JiraAccountsViewModel(dbPool: dbPool, readsAccountFlags: !Self.runsUnderXCTest)
        vm.onAccountsChanged = { [weak self] in await self?.accountsChanged() }
        vm.refresh()
        jiraAccountsViewModel = vm
        // Pickers built over a previous pool would read a stale database.
        confluenceSpacesViewModels = [:]
        // Browse-URL resolution reads jira_accounts.site_url — wire the pool
        // here, the same point the sibling VM gets its pool, so per-issue
        // links resolve from the DB instead of the frozen config keys.
        JiraConfigHelper.configure(dbPool: dbPool)
    }

    /// The Confluence spaces picker for `accountID`, created on first use
    /// (nil until the DB is open). `runner` and `syncNow` (default: the
    /// daemon's Sync Now, run after a successful select) only matter on that
    /// first call; tests pass fakes.
    /// "Grant Confluence access" runs the Jira account's own login flow with
    /// `--with-confluence` on `jiraAccountsViewModel`, so its in-flight state
    /// and errors land where every other Jira re-login's do; "Allow editing"
    /// does the same with `--with-confluence-write`; their Cancel ends it.
    @discardableResult
    func confluenceSpacesViewModel(
        forJiraAccount accountID: Int64,
        runner: CLIRunnerProtocol? = ProcessCLIRunner.makeDefault(),
        syncNow: (@MainActor () async -> Void)? = nil
    ) -> ConfluenceSpacesViewModel? {
        if let existing = confluenceSpacesViewModels[accountID] { return existing }
        guard let pool = databaseManager?.dbPool else { return nil }
        let vm = ConfluenceSpacesViewModel(
            accountID: accountID,
            dbPool: pool,
            runner: runner,
            onReconsent: { [weak self] id in
                guard let jira = self?.jiraAccountsViewModel else { return "Jira accounts are not loaded yet." }
                await jira.reloginWithConfluence(accountID: Int(id))
                return jira.error
            },
            onAllowEditing: { [weak self] id in
                guard let jira = self?.jiraAccountsViewModel else { return "Jira accounts are not loaded yet." }
                await jira.reloginWithConfluenceWrite(accountID: Int(id))
                return jira.error
            },
            onCancelReconsent: { [weak self] id in self?.jiraAccountsViewModel?.cancelConfluenceGrant(accountID: Int(id)) },
            // Best-effort, the tray's Sync Now: on a failure the daemon's next poll picks the space up.
            onSelected: syncNow ?? { [weak self] in await self?.daemonManager.syncNow() }
        )
        confluenceSpacesViewModels[accountID] = vm
        return vm
    }

    func initExternalConnections(dbPool: DatabasePool) {
        let vm = ExternalConnectionsViewModel(dbPool: dbPool)
        vm.refresh()
        externalConnectionsViewModel = vm
    }

    func initReactionDictionary(dbPool: DatabasePool) {
        let vm = ReactionDictionaryViewModel(dbPool: dbPool)
        vm.refresh()
        reactionDictionaryViewModel = vm
    }

    func initActionStrip(
        dbPool: DatabasePool,
        cliRunner: (any CLIRunnerProtocol)? = nil,
        defaults: UserDefaults = .standard,
        readsFromTower: Bool = false
    ) {
        let runner = InstalledCLIRunner()
        let controls = RecipeCustomTrackControls(
            cli: AutomationsCLI(runner: runner), formIsUp: { [weak self] in self?.bringStartFormForward() ?? false },
            direct: DirectCustomTrackControls(tower: screenTower, scanService: TrackScanService(runner: runner)))
        customTrackControls = controls
        let vm = ActionStripViewModel(dbPool: dbPool, cliRunner: cliRunner, defaults: defaults) {
            guard let runner = ProcessCLIRunner.makeDefault() else { throw CLIRunnerError.binaryNotFound }
            try await AutomationsCLI(runner: runner).wake()
        }
        // Daemon writes do not fire the counts VM's observation.
        vm.onFeedRefreshed = { [weak self] in
            await self?.sidebarCountsViewModel?.refresh()
        }
        vm.disabledFeatures = featureVisibility.disabledFeatureIDs
        if readsFromTower { attachTowerInbox(vm) }
        Task { await vm.refresh() }
        actionStripViewModel = vm
        inboxArtifactMenu = makeInboxArtifactMenu(strip: vm)
        startInboxSetup(dbPool: dbPool)
    }

    /// Not `private`: tests build the VM on a test pool (the
    /// `initSecretaryProfile` precedent) to prove it survives navigation.
    func initWorkbenches(
        dbPool: DatabasePool,
        cliRunner: (any CLIRunnerProtocol)? = ProcessCLIRunner.makeDefault(),
        notifier: WorkbenchNotifying = NotificationService.shared,
        sessionNotifier: SessionAgentNotifying = NotificationService.shared
    ) {
        let agentStates = SessionAgentStateCenter(
            dbPool: dbPool, terminalCenter: terminalCenter, notifier: sessionNotifier, probeRunner: cliRunner
        )
        let lineDelivery = SessionLineDelivery(terminalCenter: terminalCenter, conversationsFrom: dbPool)
        let vm = WorkbenchesViewModel(
            dbPool: dbPool, cli: cliRunner.map { WorkbenchCLI(runner: $0) }, defaults: workbenchDefaults,
            terminalCenter: terminalCenter, agentStates: agentStates, lineDelivery: lineDelivery,
            sessionControl: makeSessionControl(dbPool: dbPool, agentStates: agentStates, lineDelivery: lineDelivery)
        )
        vm.attachmentStore = WorkchatAttachmentStore(root: URL(fileURLWithPath: dbPool.path).deletingLastPathComponent()
            .appendingPathComponent("workchat-attachments", isDirectory: true))
        vm.tower = screenTower
        wireWorkbenchChats(vm, hasCLI: cliRunner != nil)
        vm.readDefaultAgent = { ConfigService.readWorkbenchDefaultAgent() } // Settings → Workbench → Default agent (#399, D1)
        vm.goSessionStart = cliRunner == nil ? nil : GoSessionStartWait() // Go starts new sessions (Go hub 3 Task 8)
        vm.managedPolicy = { [managedPolicy] in managedPolicy.policy }
        vm.automationsReady = { [weak self] in self?.automationsReady ?? false }
        vm.workbenchOpened = streamDeckWorkbench?.opened
        wireCodeViewer(vm, dbPool: dbPool)
        wireWorkbenchRemoved(vm)
        vm.closeTerminal = { [weak self] projectID in
            guard let center = self?.terminalCenter else { return }
            let ids = center.sessionIDs(ofWorkbench: projectID)
            await center.closeAll { ids.contains($0) }
        }
        let notices = WorkbenchNotificationCenter(dbPool: dbPool, notifier: notifier)
        vm.onWorkbenchCreated = { [weak notices] project, _ in notices?.seedBaseline(project: project) }
        vm.onOwnerWrite = { [weak notices] projectID, subject in
            notices?.recordOwnerWrite(projectID: projectID, subject: subject)
        }
        vm.isTabOnScreen = { [weak self] in
            self?.selectedDestination == .workbench
                && NSApp.windows.contains { TrayAppDelegate.isMainWindow($0) && $0.isVisible && $0.occlusionState.contains(.visible) }
        }
        notices.onPolled = { [weak vm] in await vm?.refreshOnPoll() }
        let reports = SessionReportCenter(runner: cliRunner ?? UnresolvedCLIRunner())
        reports.isTabOnScreen = { [weak vm] in vm?.isTabOnScreen() ?? false }
        reports.watchedWorkbenchID = { [weak vm] in vm?.selectedWorkbenchID }
        reports.agentState = { [weak agentStates] id in agentStates?.displayStatuses[id]?.state }
        vm.sessionReports = reports
        vm.watchman = watchmanCenter
        vm.onWorkStarted = { [weak watchmanCenter] in watchmanCenter?.blocks.started(task: $0) }
        vm.sessionCleanup = SessionCleanupCenter.forWorkbenches(runner: cliRunner, terminals: terminalCenter)
        workbenchesViewModel?.stop()
        workbenchesViewModel = vm
        workbenchNotificationCenter?.stop()
        workbenchNotificationCenter = notices
        sessionAgentStateCenter?.stop()
        sessionAgentStateCenter = agentStates
        sessionLineDelivery = lineDelivery
        sessionReportCenter?.stop()
        sessionReportCenter = reports
        replaceSpecReviewCenters(dbPool: dbPool, cliRunner: cliRunner, lineDelivery: lineDelivery, workbenches: vm)
        replaceOwnerPresence(dbPool: dbPool, cliRunner: cliRunner, workbenches: vm, agentStates: agentStates)
        // The first poll also loads the list (onPolled → reload; off screen, once a window shows).
        notices.start()
        vm.startTitleRefresh()
        vm.asks.start()
        agentStates.start()
        reports.start()
        specReviewLoopCenter?.start()
        ownerPresenceCenter?.start()
        chatQuestionEscalator?.start()
        replaceHubCenter(dbPool: dbPool, cliRunner: cliRunner, workbenches: vm, agentStates: agentStates)
        if ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] == nil {
            vm.hostRestartListURL = HostRestartList.defaultURL() // the reattach leaves the restart's rows to it
        }
        vm.startHostReattach()
        vm.followOutsideRuns() // sub-sessions and woken sessions go live without a click
        // Board #1716: sessions whose delete cleanup a quit or crash cut short are cleaned again, once.
        Task { [weak vm] in await vm?.requeueDeletingRowsAtLaunch() }
        startHostRestart() // after the reattach: it stops what the reattach adopted
        // Old pasted Workchat files go once the reattach is done; the runs
        // live then keep theirs.
        Task { [weak vm] in await vm?.sweepAttachmentsAfterReattach() }
        startHubAdoption() // after the restart step, which the hand-over awaits
        // Once: a setup re-run keeps the center and its launches in flight.
        if automationSessionCenter == nil {
            automationSessionCenter = makeAutomationSessionCenter(dbPool: dbPool, cliRunner: cliRunner)
        }
        syncAutomationSessionCenter()
        deliverAutomationPush()
    }

    /// The spec review author loop and Discuss threads (#1121, #1036): the
    /// previous centers stopped, new ones built over the session lines.
    private func replaceSpecReviewCenters(
        dbPool: DatabasePool,
        cliRunner: (any CLIRunnerProtocol)?,
        lineDelivery: SessionLineDelivery,
        workbenches vm: WorkbenchesViewModel
    ) {
        let cli = WorkbenchCLI(runner: cliRunner ?? UnresolvedCLIRunner())
        let loop = SpecReviewLoopCenter(dbPool: dbPool, delivery: lineDelivery, cli: cli)
        vm.specReviewLoop = loop
        specReviewLoopCenter?.stop()
        specReviewLoopCenter = loop
        specReviewThreadCenter?.stop()
        specReviewThreadCenter = SpecReviewThreadCenter(dbPool: dbPool, cli: cli, delivery: lineDelivery)
    }

    /// Makes the v1-host restart step once per app run (a setup re-run that
    /// rebuilds the workbenches keeps it; it reads the current ones) and
    /// runs its launch check after the reattach. None under XCTest: a test
    /// builds its own step.
    private func startHostRestart() {
        guard hostRestart == nil, ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] == nil else { return }
        let step = HostRestartStep(center: terminalCenter) { [weak self] in self?.workbenchesViewModel }
        hostRestart = step
        Task { await step.runIfNeeded() }
    }

    /// Agent analytics (#298): the previous center stopped, a new one built.
    func replaceAgentAnalytics(cliRunner: (any CLIRunnerProtocol)?, workbenches vm: WorkbenchesViewModel) {
        let analytics = AgentAnalyticsCenter(runner: cliRunner ?? UnresolvedCLIRunner())
        let coach = CoachCenter(runner: cliRunner ?? UnresolvedCLIRunner())
        analytics.isTabOnScreen = { [weak vm] in vm?.isTabOnScreen() ?? false }; coach.isTabOnScreen = analytics.isTabOnScreen
        analytics.onAgentRefused = { [weak vm] in vm?.analyticsAgent[$0] = nil }
        agentAnalyticsCenter?.stop(); coachCenter?.stop()
        (agentAnalyticsCenter, vm.agentAnalytics, coachCenter, vm.coach) = (analytics, analytics, coach, coach)
    }

    /// Claude plan limits: the previous center stopped, a new one polling.
    func initPlanUsage(dbPool: DatabasePool, cliRunner: (any CLIRunnerProtocol)?, notifier: (any PlanUsageNotifying)? = NotificationService.shared) {
        planUsageCenter?.stop()
        let center = PlanUsageCenter(dbPool: dbPool, runner: cliRunner, notifier: notifier)
        planUsageCenter = center
        syncPlanUsageFeatureState()
        center.start()
    }

    /// The presence center and the question escalator for a rebuilt
    /// workbench state, the previous ones stopped.
    private func replaceOwnerPresence(
        dbPool: DatabasePool,
        cliRunner: (any CLIRunnerProtocol)?,
        workbenches vm: WorkbenchesViewModel,
        agentStates: SessionAgentStateCenter
    ) {
        ownerPresenceCenter?.stop()
        ownerPresenceCenter = makeOwnerPresenceCenter(dbPool: dbPool, workbenches: vm)
        chatQuestionEscalator?.stop()
        chatQuestionEscalator = cliRunner.map { makeChatQuestionEscalator(runner: $0, workbenches: vm, agentStates: agentStates) }
        wireChatQuestionEscalation(agentStates: agentStates)
    }

    /// The escalation is the one subscriber of both hooks: every resolve of
    /// the agent states and every presence change evaluate it.
    private func wireChatQuestionEscalation(agentStates: SessionAgentStateCenter) {
        guard let escalator = chatQuestionEscalator else { return }
        agentStates.onResolved = { [weak escalator] in escalator?.evaluate() }
        if let ownerPresenceCenter { escalator.follow(presence: ownerPresenceCenter) }
    }

    /// The escalation runner reading the agent states and prompt drafts (its
    /// triggers and presence are wired by `wireChatQuestionEscalation`); a filed ask is
    /// read at once by the asks poll, and the session's row again (its
    /// question is gone).
    private func makeChatQuestionEscalator(
        runner: any CLIRunnerProtocol,
        workbenches vm: WorkbenchesViewModel,
        agentStates: SessionAgentStateCenter
    ) -> ChatQuestionEscalator {
        let escalator = ChatQuestionEscalator(runner: runner)
        let terminals = terminalCenter
        escalator.sessions = { [weak agentStates] in
            ChatQuestionEscalator.Sessions(
                rows: agentStates?.rows ?? [], liveIDs: terminals.liveAgentIDs, startedAt: terminals.startedAt
            )
        }
        escalator.hasOwnerDraft = { terminals.drafts[$0]?.holdsText == true }
        escalator.onFiled = { [weak vm, weak agentStates] projectID in
            agentStates?.refresh()
            Task { await vm?.asks.refreshIfChanged(projectID: projectID) }
        }
        return escalator
    }

    /// The presence center reading the workbench page through `vm`, only
    /// while the Workbench tab is shown in the key main window.
    private func makeOwnerPresenceCenter(dbPool: DatabasePool, workbenches vm: WorkbenchesViewModel) -> OwnerPresenceCenter {
        let center = OwnerPresenceCenter(writer: OwnerPresenceCenter.databaseWriter(dbPool))
        center.screen = { [weak self, weak vm] in
            guard let self, let vm else { return .other }
            // Every observable input is read whatever the window, so the
            // center's tracker sees the same state when the window turns key.
            let onTab = selectedDestination == .workbench
            let shown = vm.ownerPresenceScreen()
            return onTab && mainWindowIsKey() ? shown : .other
        }
        return center
    }

    @ObservationIgnored private var ownerGeneration = 0
    @ObservationIgnored private var appliedOwnerGeneration = 0
    @ObservationIgnored private var connectedSourcesGeneration = 0
    @ObservationIgnored private var appliedConnectedSourcesGeneration = 0
    /// The refresh `completeOnboarding()` kicked off — held so tests can
    /// await it.
    @ObservationIgnored private(set) var connectedSourcesRefresh: Task<Void, Never>?
    /// The sidebar counts' build `completeOnboarding()` kicked off (tests cancel it).
    @ObservationIgnored private(set) var sidebarCountsSetup: Task<Void, Never>?

    /// Re-reads which sources are connected, so a tab whose source was just
    /// connected (or removed) in Settings shows (or hides) at once. A failed
    /// read keeps the last value (logged), like `refreshOwner()`.
    ///
    /// Reads run off the main actor and can finish out of order; each one
    /// takes a generation number and writes only if no later-started read
    /// has written yet, so an older read never overwrites a newer one.
    func refreshConnectedSources() async {
        do { try await readConnectedSources() } catch {
            print("[AppState] connected sources read failed, keeping the last value: \(error.localizedDescription)")
        }
    }

    /// `refreshConnectedSources()` for a caller that reads again after a failure.
    private func readConnectedSources() async throws {
        guard let pool = databaseManager?.dbPool else { return }
        connectedSourcesGeneration += 1
        let wasOnboarding = needsOnboarding
        let generation = connectedSourcesGeneration
        let sources = try await pool.read { db in try ConnectedSources.fetch(db) }
        guard generation > appliedConnectedSourcesGeneration else { return }
        appliedConnectedSourcesGeneration = generation
        featureVisibility.connectedSources = sources
        featureVisibility.sourcesRead = true
        let previous = lastReadConnectedSources
        lastReadConnectedSources = sources
        // Onboarding's own connects (before or after the read) pick
        // their features there.
        guard let previous, !wasOnboarding, !needsOnboarding else { return }
        let goals = SourceConnectPrompt.goals(newlyConnectedFrom: previous, to: sources)
        if !goals.isEmpty { featureSuggestionCheck = Task { await suggestFeatures(for: goals) } }
    }

    /// Re-resolves `owner` off the main thread. A failed read keeps the last value (logged):
    /// a transient error must not flip a known owner to unknown and hide Generate.
    /// Like `refreshConnectedSources()`, an older read never overwrites a newer one.
    func refreshOwner() async {
        guard let pool = databaseManager?.dbPool else { return }
        ownerGeneration += 1
        let generation = ownerGeneration
        do {
            let resolved = try await pool.read { db in try OwnerQueries.resolveWithPending(db) }
            guard generation > appliedOwnerGeneration else { return }
            appliedOwnerGeneration = generation
            (owner, ownerPendingSource) = resolved
        } catch {
            print("[AppState] owner resolve failed, keeping the last value: \(error.localizedDescription)")
        }
    }
}
