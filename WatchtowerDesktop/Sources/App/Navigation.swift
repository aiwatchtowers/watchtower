import SwiftUI
import WatchtowerCore

struct NavigationRoot: View {
    @Environment(AppState.self) private var appState

    enum Screen: Equatable {
        case splash, databaseKey, ambiguousWorkspace, onboarding, main
    }

    /// Which top-level screen launch state selects. The key screen wins over
    /// everything but the splash: a lost key must never fall into onboarding,
    /// whose Goals would run `workspace init` over the old workspace. The
    /// ambiguous-workspace screen wins over onboarding: with no workspace
    /// picked there is no database to onboard into. While the encryption
    /// step's child runs (`encrypting`; Try Again and the restore's reopen
    /// re-run it from the key screen) the splash shows, with its progress
    /// and Skip (db encryption spec §6.1); the key screen returns once it
    /// ends, if the open still fails.
    static func screen(
        isLoading: Bool,
        ambiguousWorkspaces: [String],
        databaseKeyFailure: DatabaseKeyFailure?,
        needsOnboarding: Bool,
        encrypting: Bool = false
    ) -> Screen {
        if isLoading || encrypting { return .splash }
        if databaseKeyFailure != nil { return .databaseKey }
        if !ambiguousWorkspaces.isEmpty { return .ambiguousWorkspace }
        return needsOnboarding ? .onboarding : .main
    }

    /// The Enter recovery phrase sheet shows while its model exists; a
    /// dismissal (Escape) drops the model and the phrase.
    private var recoveryUnlockShown: Binding<Bool> {
        Binding(
            get: { appState.databaseKeyRecovery.unlock != nil },
            set: { shown in if !shown { appState.dismissRecoveryUnlock() } }
        )
    }

    var body: some View {
        switch Self.screen(
            isLoading: appState.isLoading,
            ambiguousWorkspaces: appState.ambiguousWorkspaces,
            databaseKeyFailure: appState.databaseKeyFailure,
            needsOnboarding: appState.needsOnboarding,
            encrypting: appState.databaseEncryption.isEncrypting
        ) {
        case .splash:
            SplashView(compaction: appState.databaseCompaction, encryption: appState.databaseEncryption)
        case .databaseKey:
            if let model = appState.databaseKeyScreenModel {
                DatabaseKeyView(
                    model: model,
                    isWorking: appState.isDatabaseKeyActionRunning,
                    startFreshError: appState.startFreshError ?? appState.databaseKeyRecovery.chooseFileError,
                    restore: appState.databaseRestore
                ) { action in
                    switch action {
                    case .enterRecoveryPhrase: appState.openRecoveryUnlock()
                    case .chooseRecoveryFile: appState.chooseRecoveryFile()
                    case .startFresh: Task { await appState.startFreshFromKeyScreen() }
                    case .checkAgain, .tryAgain: Task { await appState.retryDatabaseKeyOpen() }
                    case .restoreUnencryptedCopy: appState.databaseRestore.askToRestore()
                    case .reportProblem: appState.reportProblem()
                    case .quit: NSApp.terminate(nil)
                    }
                }
                .sheet(isPresented: recoveryUnlockShown) {
                    if let unlock = appState.databaseKeyRecovery.unlock {
                        RecoveryUnlockSheet(model: unlock)
                    }
                }
            }
        case .ambiguousWorkspace:
            AmbiguousWorkspaceView(candidates: appState.ambiguousWorkspaces) {
                appState.reinitializeAfterOnboarding()
            }
        case .onboarding:
            OnboardingV2View {
                appState.reinitializeAfterOnboarding()
            }
        case .main:
            // The welcome tour sits over the main screen, never in its place:
            // the screen keeps its state, and is off (keys included) under it.
            let shown = appState.isWelcomeTourShown
            MainNavigationView()
                .disabled(shown)
                .allowsHitTesting(!shown)
                .accessibilityHidden(shown)
                .overlay {
                    if shown { WelcomeTourScreen() }
                }
                .onAppear { appState.evaluateWelcomeTourAutoShow() }
                .onChange(of: appState.welcomeTourAutoShowInputs) { _, _ in appState.evaluateWelcomeTourAutoShow() }
                // A sheet on the main window holds auto-show; its end is no
                // observed input. The next turn: it may still be attached.
                .onReceive(NotificationCenter.default.publisher(for: NSWindow.didEndSheetNotification)) { _ in
                    DispatchQueue.main.async { appState.evaluateWelcomeTourAutoShow() }
                }
        }
    }
}

/// What the splash says under its progress view while a launch step's child
/// runs: the line, the subtitle, and whether Skip for now shows.
struct SplashProgress: Equatable {
    let line: String
    let subtitle: String
    let canSkip: Bool

    /// The encryption step's while it encrypts (db encryption spec §6.5),
    /// else compaction's running phase, timed from that phase's start; nil
    /// when no child runs.
    @MainActor
    static func current(compaction: DatabaseCompactionStep, encryption: DatabaseEncryptionStep?) -> Self? {
        if let encryption, case let .encrypting(bytes) = encryption.phase {
            return Self(
                line: DatabaseEncryptionCopy.progressLine(bytes: bytes, elapsedSeconds: encryption.elapsedSeconds),
                subtitle: DatabaseEncryptionCopy.subtitle,
                canSkip: encryption.canSkip
            )
        }
        let line: String
        switch compaction.phase {
        case .updatingSearchIndex:
            line = DatabaseCompactionStep.searchIndexLine(elapsedSeconds: compaction.phaseElapsedSeconds)
        case let .compacting(dbBytes):
            line = DatabaseCompactionStep.progressLine(dbBytes: dbBytes, elapsedSeconds: compaction.phaseElapsedSeconds)
        case .idle, .checking, .finished:
            return nil
        }
        return Self(line: line, subtitle: DatabaseCompactionStep.subtitle, canSkip: compaction.canSkip)
    }
}

struct SplashView: View {
    /// The launch's compaction step: while its child runs (search index
    /// update, then compaction), the phase's line, subtitle and (from 15 s)
    /// Skip sit under the progress view.
    let compaction: DatabaseCompactionStep
    /// The launch's encryption step, before compaction: the same while it
    /// encrypts.
    var encryption: DatabaseEncryptionStep?
    @State private var opacity: Double = 0

    var body: some View {
        SplashContent(progress: SplashProgress.current(compaction: compaction, encryption: encryption)) {
            if let encryption, encryption.canSkip {
                encryption.skip()
            } else {
                compaction.skip()
            }
        }
        .opacity(opacity)
        .onAppear {
            withAnimation(.easeIn(duration: 0.4)) {
                opacity = 1
            }
        }
    }
}

/// The splash itself: the banner, the progress view and, while a launch
/// step's child runs, its line, subtitle and Skip for now.
struct SplashContent: View {
    let progress: SplashProgress?
    let onSkip: () -> Void

    var body: some View {
        VStack(spacing: 24) {
            Spacer()

            BannerImage(maxWidth: 360)

            ProgressView()
                .scaleEffect(0.8)
                .padding(.top, 8)

            if let progress {
                VStack(spacing: Spacing.compact) {
                    Text(progress.line)
                        .font(.callout)
                        .monospacedDigit()
                    Text(progress.subtitle)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                    if progress.canSkip {
                        Button("Skip for now", action: onSkip)
                            .padding(.top, Spacing.small)
                    }
                }
            }

            Spacer()
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(Color(nsColor: .windowBackgroundColor))
    }
}

/// The detail header's database notice (db encryption spec §6.5): nothing
/// while the daemon banner shows, else a Stage 3 notice — this launch's
/// encryption notice, then the done notice — else compaction's, shown once
/// the Stage 3 ones are answered.
enum LaunchDatabaseNotice: Equatable {
    case encryption(String)
    case done(EncryptionDoneNotice)
    case compaction(String)

    static func current(
        daemonBannerShown: Bool,
        encryption: String?,
        done: EncryptionDoneNotice? = nil,
        compaction: String?
    ) -> Self? {
        if daemonBannerShown { return nil }
        if let encryption { return .encryption(encryption) }
        if let done { return .done(done) }
        return compaction.map(Self.compaction)
    }

    var text: String {
        switch self {
        case let .encryption(text), let .compaction(text): text
        case let .done(notice): notice.text
        }
    }
}

/// The done notice (spec §6.5, mockup §3): the text, the plaintext backups'
/// line with the delete's refusal under it, **Delete N plaintext backups
/// (<size>)…** (plain, behind a confirm whose default is Cancel), **Prepare
/// to move to a new Mac…** (the prominent one) and ✕. `HostRestartNotice`'s
/// shape.
struct EncryptionDoneNoticeView: View {
    let notice: EncryptionDoneNotice
    var copiesCount = 0
    var isDeleting = false
    var onPrepare: () -> Void = {}
    var onDelete: () -> Void = {}
    var onDismiss: () -> Void = {}

    @State private var confirmingDelete = false

    var body: some View {
        HStack(alignment: .center, spacing: Spacing.medium) {
            Image(systemName: "info.circle.fill").foregroundStyle(.secondary)
            VStack(alignment: .leading, spacing: Spacing.small) {
                Text(notice.text)
                    .font(.callout)
                    .fixedSize(horizontal: false, vertical: true)
                if let copiesLine = notice.copiesLine {
                    Text(copiesLine)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                if let listError = notice.listError {
                    Text(listError)
                        .font(.caption)
                        .foregroundStyle(Tone.error)
                        .fixedSize(horizontal: false, vertical: true)
                }
                if let deleteError = notice.deleteError {
                    Text(deleteError)
                        .font(.caption)
                        .foregroundStyle(Tone.error)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            if let deleteButton = notice.deleteButton {
                Button(deleteButton) { confirmingDelete = true }
                    .buttonStyle(.kitSecondary)
                    .disabled(isDeleting)
            }
            Button(EncryptionDoneNotice.prepareButton, action: onPrepare)
                .buttonStyle(.kitPrimary)
            Button(action: onDismiss) {
                Image(systemName: "xmark")
            }
            .buttonStyle(.borderless)
            .help("Dismiss")
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.regular)
        .background(Fill.card)
        .alert(confirm.title, isPresented: $confirmingDelete) {
            Button(confirm.confirmTitle, role: .destructive, action: onDelete)
            Button(confirm.cancelTitle, role: .cancel) {}
                .keyboardShortcut(.defaultAction)
        } message: {
            Text(confirm.message)
        }
    }

    private var confirm: EncryptionDoneNotice.DeleteConfirm {
        EncryptionDoneNotice.deleteConfirm(count: copiesCount)
    }
}

/// A launch step's notice (encryption: disk, in use, failed, gave up, no
/// atomic swap; compaction: disk short, gave up): non-blocking, shown until
/// dismissed, in the daemon banner's slot when that has nothing to say
/// (`LaunchDatabaseNotice`).
struct DatabaseCompactionNoticeView: View {
    let text: String
    let onDismiss: () -> Void

    var body: some View {
        HStack(spacing: Spacing.regular) {
            Image(systemName: "info.circle.fill").foregroundStyle(.secondary)
            Text(text).font(.callout).lineLimit(2)
            Spacer()
            Button(action: onDismiss) {
                Image(systemName: "xmark")
            }
            .buttonStyle(.borderless)
            .help("Dismiss")
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.regular)
        .background(Fill.card)
    }
}

/// The top of the menu column, on every tab: the fold/unfold toggle and the "?" at its trailing edge; in the icon rail
/// the "?" stands under the toggle. The row is the window's, so a new tab has both by itself.
struct SidebarTopRow: View {
    @Environment(AppState.self) private var appState
    @Binding var showMenu: Bool

    var body: some View {
        @Bindable var appState = appState
        // One layout or the other over the same two buttons, so an open card stays through ⌘B.
        let layout = showMenu ? AnyLayout(HStackLayout(spacing: 0)) : AnyLayout(VStackLayout(spacing: Spacing.regular))
        layout {
            Button {
                withAnimation(.easeInOut(duration: 0.2)) {
                    showMenu.toggle()
                }
            } label: {
                Image(systemName: "sidebar.leading")
                    .foregroundStyle(.secondary)
            }
            .buttonStyle(.borderless)
            .help(showMenu ? "Collapse Menu (⌘B)" : "Expand Menu (⌘B)")
            .keyboardShortcut("b", modifiers: [.command])
            .frame(maxWidth: .infinity, alignment: showMenu ? .leading : .center)

            ScreenHelpButton(isOn: appState.isScreenHelpShown) { appState.toggleScreenHelp() }
                .popover(isPresented: $appState.isScreenHelpShown, arrowEdge: .trailing) {
                    ScreenHelpCard(destination: appState.screenHelp.destination)
                        .popoverSurface()
                }
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 6)
    }
}

struct MainNavigationView: View {
    @Environment(AppState.self) private var appState
    @Environment(\.openWindow) private var openWindow
    /// The full menu (true) or the icon rail ⌘B folds it into, kept across launches.
    @AppStorage("sidebar.menuExpanded") private var showMenu = true

    /// Menu column widths: the full menu, and the icon rail ⌘B folds it into.
    private static let menuWidth: CGFloat = 180
    private static let railWidth: CGFloat = 52

    /// The notice slot's view: the done notice with its buttons, any other
    /// with ✕ alone.
    @ViewBuilder
    private func launchDatabaseNoticeView(_ notice: LaunchDatabaseNotice) -> some View {
        switch notice {
        case let .done(done):
            let center = appState.encryptionDone
            EncryptionDoneNoticeView(
                notice: done,
                copiesCount: center.copies.count,
                isDeleting: center.isDeleting,
                onPrepare: { center.prepare() },
                onDelete: { center.deleteCopies() },
                onDismiss: { center.dismiss() }
            )
        case .encryption:
            DatabaseCompactionNoticeView(text: notice.text) { appState.databaseEncryption.dismissNotice() }
        case .compaction:
            DatabaseCompactionNoticeView(text: notice.text) { appState.databaseCompaction.dismissNotice() }
        }
    }

    var body: some View {
        @Bindable var state = appState
        VStack(spacing: 0) {
            // Content
            HStack(spacing: 0) {
                // Menu column: the full menu, or the icon rail when folded (⌘B).
                VStack(spacing: 0) {
                    SidebarTopRow(showMenu: $showMenu)

                    SidebarView(selection: $state.selectedDestination, compact: !showMenu)
                }
                .frame(width: showMenu ? Self.menuWidth : Self.railWidth)
                .clipped()
                .background(Color(nsColor: .windowBackgroundColor))

                Divider()

                detailView
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .detailBackground()
                    .safeAreaInset(edge: .top, spacing: 0) {
                        VStack(spacing: 0) {
                            // The one-time v1-host restart (go hub spec §8 p. 4b): above the rest.
                            if let step = appState.hostRestart, let notice = step.notice {
                                HostRestartNotice(notice: notice, onPress: { Task { await step.pressContinue() } },
                                                  onSecondary: { Task { await step.pressSetAside() } })
                            }
                            if let banner = appState.daemonBanner {
                                DaemonBannerView(
                                    banner: banner,
                                    onStart: { appState.startDaemonFromBanner() },
                                    onOpenLogs: { openWindow(id: "logs") },
                                    onDismiss: { appState.dismissDaemonBanner() }
                                )
                            }
                            if let notice = LaunchDatabaseNotice.current(
                                daemonBannerShown: appState.daemonBanner != nil,
                                encryption: appState.databaseEncryption.notice,
                                done: appState.encryptionDone.notice,
                                compaction: appState.databaseCompaction.notice
                            ) {
                                launchDatabaseNoticeView(notice)
                            }
                        }
                    }
            }

            StatusBarView()
        }
        .background(Color(nsColor: .windowBackgroundColor))
        .overlay(alignment: .topTrailing) {
            if let kind = appState.chatPanel, let chatVM = kind == .help ? appState.helpViewModel : appState.chatViewModel {
                HelpChatPanel(chatVM: chatVM, kind: kind)
                    .id(kind)
                    .padding(12)
            }
        }
        .alert(
            "Google Calendar disconnected",
            // Revoked and not answered yet; waits while the welcome tour is up.
            isPresented: Binding(
                get: { appState.showsCalendarReconnect },
                set: { if !$0 { appState.calendarViewModel?.dismissReconnect() } }
            )
        ) {
            Button("Reconnect") {
                appState.reconnectGoogleCalendar(accountID: appState.calendarViewModel?.authState?.accountID)
            }
            Button("Later", role: .cancel) {}
        } message: {
            Text("Your Google authorization expired or was revoked. Reconnect to resume calendar sync.")
        }
        // After a connect in the Connections tab: the related-features offer.
        .modifier(FeatureSuggestionPresenter(appState: appState))
        // Background AI consent: the upgrade sheet and the owner's re-entry (#1886).
        .modifier(BackgroundAIConsentPresenter(appState: appState))
        .onAppear { applyFeatureFallback() }
        .onChange(of: appState.featureVisibility.disabledFeatureIDs) { _, _ in applyFeatureFallback() }
        .onChange(of: appState.featureVisibility.connectedSources) { _, _ in applyFeatureFallback() }
        .onChange(of: appState.moduleTabs) { _, _ in applyFeatureFallback() }
        // Direct writes (deep links, the Inbox, Catch-Up cards) must not
        // land on a hidden tab either.
        .onChange(of: appState.selectedDestination) { _, new in
            applyFeatureFallback()
            if new == .chat { appState.chatPanelFollowsTab() }
        }
    }

    /// The Automations tab's links out of a run's steps.
    private var automationsTabActions: AutomationsTabActions {
        var actions = AutomationsTabActions()
        actions.builtin = BuiltinCardActions(
            setEnabled: { await appState.setBuiltinEnabled($0, on: $1) },
            saveParameters: { await appState.saveBuiltinParameters($0) },
            openInbox: { appState.openBuiltinInInbox(automationID: $0, defaultFolder: $1) }
        )
        actions.onOpenInbox = { _ in appState.selectedDestination = .inbox }
        actions.onOpenSession = { projectID, sessionID in
            guard let vm = appState.workbenchesViewModel else { return }
            appState.selectedDestination = .workbench
            Task { await vm.showAutomationSession(sessionID, projectID: projectID) }
        }
        actions.onOpenAsk = { projectID, askID in
            guard let vm = appState.workbenchesViewModel else { return }
            appState.selectedDestination = .workbench
            Task { await vm.showAsk(askID, projectID: projectID) }
        }
        actions.onOpenProjectSetup = {
            appState.openAutomationPush(AutomationPushTarget(
                place: .projectSetup, path: $0.path, automationID: $0.automationID, workbenchID: $0.workbenchID))
        }
        return actions
    }

    private func automationHooks(_ vm: AutomationsViewModel) -> AutomationEditorChatHooks {
        // Personal recipes live in <workspace>/automations, beside the database.
        let workspaceDir = (appState.databaseManager?.dbPool.path as NSString?)?.deletingLastPathComponent ?? ""
        let workbenches = (appState.workbenchesViewModel?.summaries ?? []).map { AutomationScopeChoice.forWorkbench($0.project) }
        let panels = appState.automationTemplatePanels
        let template = { (name: String) in vm.templates.first { $0.name == name } }
        return AutomationEditorChatHooks(
            scopes: [.personal] + workbenches,
            workspaceDir: workspaceDir,
            draftContextID: { appState.draftContextID(for: $0) },
            makeNewChat: { try await appState.newAutomationEditorChat(contextID: $0, scope: $1) },
            makeEditChat: { try await appState.automationEditorChat(automationID: $0) },
            templatePanel: { name, scope in template(name).flatMap { panels?.panel(for: $0, scope: scope) } },
            startTemplate: { name, scope in template(name).flatMap { panels?.start($0, scope: scope) } }
        )
    }

    /// Redirects away from the current tab when it becomes hidden — a
    /// feature was just disabled, or a persisted selection from a previous
    /// launch points at a tab that's now gated off. Runs once at appear
    /// (stale persisted selection), on every live feature-list,
    /// connected-source or module change, and on every selection change, sharing the
    /// same pure `fallbackDestination` rule.
    private func applyFeatureFallback() {
        if let fallback = SidebarDestination.fallbackDestination(
            current: appState.selectedDestination,
            disabled: appState.featureVisibility.disabledFeatureIDs,
            connected: appState.featureVisibility.connectedSources,
            modules: appState.moduleTabs
        ) {
            appState.selectedDestination = fallback
        }
    }

    @ViewBuilder
    private var detailView: some View {
        switch appState.selectedDestination {
        case .home:
            HomeView()
        case .chat:
            ChatView()
        case .catchUp:
            if let vm = appState.catchUpViewModel {
                CatchUpView(vm: vm, firstSync: appState.firstSyncLine, emptyState: appState.emptyStateContext)
            } else {
                Text("Catch Up unavailable")
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        case .inbox:
            ActionStripView()
        case .calendar:
            CalendarEventsView()
        case .targets:
            TargetsListView()
        case .workbench:
            if let vm = appState.workbenchesViewModel {
                WorkbenchesView(vm: vm)
            } else {
                Text("Workbench unavailable")
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        case .automations:
            if let vm = appState.automationsViewModel {
                AutomationsView(
                    vm: vm,
                    actions: automationsTabActions,
                    emptyStateContext: appState.emptyStateContext,
                    editor: appState.automationEditorCenter,
                    pushCenter: appState.automationPushCenter,
                    hooks: automationHooks(vm),
                    reactionDictionary: appState.reactionDictionaryViewModel,
                    isApplyingFeatures: appState.featureManager.isApplying,
                    backgroundAI: appState.backgroundAI,
                    onAllowBackgroundAI: { appState.presentBackgroundAIConsent() },
                    policyBlocked: { [appState] automation in
                        AutomationPolicyBlock.isBlocked(
                            automation, policy: appState.managedPolicy.policy,
                            connections: appState.externalConnectionsViewModel?.connections
                        )
                    }
                )
                // The policy check needs the Quick Connections (#608).
                .onAppear { appState.externalConnectionsViewModel?.refresh() }
            } else {
                Text("Automations unavailable")
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        case .digests:
            DigestListView()
        case .people:
            PeopleListView()
        case .memory:
            if let vm = appState.memoryViewModel {
                MemoryView(vm: vm, emptyState: appState.emptyStateContext)
            } else {
                Text("Memory unavailable")
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        case .statistics:
            StatisticsView()
        case .connections:
            ConnectionsTabView()
        case .usage:
            UsageView()
        case .mcpServer:
            MCPServerView()
        case .notifications:
            NotificationsView(
                vm: appState.notificationsViewModel,
                idleCaption: AgentSessionCaps.idleNoticeCaption(),
                hooks: appState.notificationsScreenHooks
            )
        }
    }
}

// MARK: - Onboarding


