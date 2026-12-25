import GRDB
import SwiftUI
import WatchtowerCore

/// Frame of the now-line marker row in the meetings scroll view's named
/// coordinate space; nil when no marker is rendered.
private struct NowLineFramePreferenceKey: PreferenceKey {
    static let defaultValue: CGRect? = nil
    static func reduce(value: inout CGRect?, nextValue: () -> CGRect?) {
        value = value ?? nextValue()
    }
}

/// Reference box for the marker's last published frame — mutating it does not
/// invalidate the view, unlike a plain `@State CGRect?`.
private final class NowLineFrameBox {
    var value: CGRect?
}

/// Tells the reads of the tab apart. A reference, so it can still be changed
/// when the view goes away.
private final class TabReads {
    /// The newest event being opened; leaving the tab raises it too.
    var openingEvent = 0
    /// Counts the times the tab was left.
    var timesLeft = 0
    var health = ReadOrder()
}

/// Watches what the schedule is built from. Apart from the tab's body, which
/// the compiler could not check in one piece with it.
private struct ScheduleUpdates: ViewModifier {
    let savedTick: Int
    let writeTick: Int
    let days: [DayEvents]
    let recordings: [RecordingListItem]
    let isSearchOpen: Bool
    let recordingsChanged: () -> Void
    let rebuild: () -> Void
    let searchOpened: () -> Void

    func body(content: Content) -> some View {
        content
            // Keyed on the save counter, not on the recorder settling: with capture
            // decoupled from the queue, a transcript can land while another job is
            // still queued or a failed one lingers — `phase` never reaches `.idle`
            // then, and the new row would never appear.
            .onChange(of: savedTick) { _, _ in recordingsChanged() }
            // A delete or an edit begun in the search can finish after it closed.
            .onChange(of: writeTick) { _, _ in recordingsChanged() }
            .onChange(of: days) { _, _ in rebuild() }
            .onChange(of: recordings) { _, _ in rebuild() }
            .onChange(of: isSearchOpen) { _, isOpen in
                // A recording may have been renamed or deleted in the search.
                if isOpen { searchOpened() } else { recordingsChanged() }
            }
    }
}

/// Unified master-detail "Meetings" screen for the Calendar tab: one
/// chronological list merging calendar events and recordings (an event with
/// recordings is one row; an ad-hoc or orphaned recording is its own row —
/// see `MeetingListBuilder`), with `MeetingDetailView` as the right pane.
struct CalendarEventsView: View {
    @Environment(AppState.self) private var appState
    private let google: GoogleConnectFlow
    @State private var expandedAllDayDates: Set<Date> = []
    @State private var userNotes: String = ""
    @State private var selectedMeeting: MeetingSelection?
    @State private var recordings: [RecordingListItem] = []
    @State private var sections: [MeetingDaySection] = []
    /// Event id the meetings list should scroll to on next appearance/change —
    /// set by the recording→event deep link, consumed once.
    @State private var scrollTargetEventID: String?
    /// Why the event of a link did not open; until dismissed or the next link.
    @State private var eventLinkError: String?
    /// One-shot latch for the Today landing (`autoScrollToTodayOnce`): armed
    /// per screen life, consumed by the first scroll attempt that has
    /// non-empty `sections` — or by a deep link superseding it.
    @State private var didAutoScrollToToday = false
    @State private var showAddEmailAccountSheet = false
    @State private var showAddCalendarAccountSheet = false
    /// Why a connected calendar may show no events (#740) — re-read on a
    /// short loop while the tab is open, so it clears once the sync lands.
    @State private var syncHealth: CalendarSyncHealth = .ok
    @State private var syncHealthError: String?
    @State private var syncHealthReadFailed = false
    @State private var isRestartingSync = false
    /// Derived tri-state position of the now-line marker relative to the
    /// viewport (nil while no marker is rendered — no Today section). Storing
    /// the derived state instead of the raw frame means scroll ticks don't
    /// invalidate the whole non-lazy list — only actual visibility
    /// transitions do. Drives the floating "Now" button.
    @State private var nowLineVisibility: NowLine.Visibility?
    /// Last frame published by the marker row, boxed in a reference type so
    /// updating it never invalidates the view tree — it only feeds
    /// `updateNowLineVisibility` when either geometry input changes.
    @State private var lastNowLineFrame = NowLineFrameBox()
    /// Try again runs, after the calendars' first read failed.
    @State private var isCheckingAgain = false
    @State private var reads = TabReads()
    /// Reads the event of a recording again; a test replaces it.
    typealias EventLinkReader = @Sendable (DatabasePool, String) async throws -> CalendarQueries.EventLink?
    private let readEventLink: EventLinkReader

    /// Between two passes over the calendars' state; a test replaces it.
    private let pause: @Sendable () async throws -> Void

    /// `google` nil = the app's one flow.
    init(
        google: GoogleConnectFlow? = nil,
        pause: @escaping @Sendable () async throws -> Void = { try await Task.sleep(for: .seconds(15)) },
        readEventLink: @escaping EventLinkReader = { pool, id in
            try await pool.read { try CalendarQueries.fetchEventLink($0, id: id) }
        }
    ) {
        self.google = google ?? .shared
        self.pause = pause
        self.readEventLink = readEventLink
    }

    // MARK: - Presence

    /// A Google sign-in runs, wherever it was started.
    private var signInRunning: Bool {
        google.isRunning || appState.googleAccountsViewModel?.isConnecting == true
    }

    /// Any source counts: a Google account, or one CalDAV or ICS account that works.
    private var presence: CalendarPresence {
        let status = google.calendar
        let accounts = appState.calendarAccountsViewModel
        return .next(
            after: appState.calendarPresence,
            google: status.hasRead ? status.isConnected : nil,
            other: accounts?.hasRead == true ? accounts?.accounts.contains { $0.isOK } : nil,
            readFailed: status.readFailed || accounts?.readError != nil,
            signInRunning: signInRunning)
    }

    /// What is on screen. The first calendar shows once `follow` has stored it:
    /// it opens the search with it, so an open recording is never built anew.
    private var shownPresence: CalendarPresence {
        appState.calendarPresence == .none && presence == .connected ? .none : presence
    }

    /// Stores the presence and does what its change asks for. It can be called
    /// at any time; with nothing changed it looks only at a waiting link.
    private func follow(appeared: Bool = false) {
        let before = appState.calendarPresence
        let now = presence
        if now != before {
            appState.calendarPresence = now
            eventLinkError = nil
            // Nobody read the recordings behind the schedule.
            if now == .none { appState.recordingSearch?.rereadIfEmpty() }
        }
        if now == .connected, appeared || before != .connected, let vm = appState.calendarViewModel {
            // The schedule is new on screen, so it lands on Today.
            if before != .connected { didAutoScrollToToday = false }
            loadSchedule(vm)
        }
        followPendingLink()
        // The recording that was read without a calendar stays open.
        if before == .none, now == .connected, appState.pendingCalendarEventID == nil,
           let search = appState.recordingSearch, !search.isOpen, search.openRecordingID != nil {
            search.open(takesKeyboard: false)
        }
    }

    private func followPendingLink() {
        guard let id = appState.pendingCalendarEventID else { return }
        switch appState.calendarPresence.linkAction(signInRunning: signInRunning) {
        case .wait: break
        case .open: if let vm = appState.calendarViewModel { openPendingEvent(in: vm) }
        // The status on hand can be older than a sign-in made in Settings.
        case .drop: rereadAndFollow(link: id)
        }
    }

    /// Reads the calendars once more and follows what they say. Without a
    /// calendar `link` leads nowhere, and goes without a word, also when the tab
    /// was left meanwhile. A tab that was left opens nothing: its link waits.
    private func rereadAndFollow(link: String?) {
        let reads = reads
        let timesLeft = reads.timesLeft
        Task {
            await refreshSyncHealth()
            if let link, appState.pendingCalendarEventID == link,
               presence.linkAction(signInRunning: signInRunning) == .drop {
                NSLog("CalendarEventsView: deep-linked event %@ dropped: no calendar", link)
                appState.pendingCalendarEventID = nil
            }
            if timesLeft == reads.timesLeft { follow() }
        }
    }

    // MARK: - Body

    var body: some View {
        VStack(spacing: 0) {
            if let vm = appState.googleAccountsViewModel {
                topSignInLine(vm)
            }
            if let eventLinkError, shownPresence == .connected {
                WriteErrorBanner(message: eventLinkError) { self.eventLinkError = nil }
            }
            screen
        }
        .animation(.easeInOut(duration: 0.25), value: selectedMeeting)
        .onAppear {
            follow(appeared: true)
            appState.autoDownloadTranscriptionModel()
        }
        // An event read that ends after the tab was left opens nothing.
        .onDisappear {
            reads.openingEvent += 1
            reads.timesLeft += 1
        }
        .onChange(of: presence) { _, _ in follow() }
        .onChange(of: appState.calendarViewModel == nil) { _, _ in follow(appeared: true) }
        .onChange(of: appState.pendingCalendarEventID) { _, _ in followPendingLink() }
        // A sign-in ended: read what it brought now, not at the next pass.
        .onChange(of: signInRunning) { _, isRunning in
            if !isRunning { rereadAndFollow(link: appState.pendingCalendarEventID) }
        }
        .onChange(of: showsConnectScreen, initial: true) { _, isShown in
            // Its search field went with the last recording.
            if isShown { appState.recordingSearch?.close() }
        }
        .modifier(scheduleUpdates)
        .task {
            while !Task.isCancelled {
                await refreshSyncHealth()
                refreshHiddenList()
                do { try await pause() } catch { return }
            }
        }
        .sheet(isPresented: $showAddEmailAccountSheet) {
            AddEmailAccountView()
                .environment(appState)
        }
        .sheet(isPresented: $showAddCalendarAccountSheet) {
            AddCalendarAccountView()
                .environment(appState)
        }
    }

    /// The recordings are one view with and without a calendar, so the open one
    /// stays through the change.
    @ViewBuilder
    private var screen: some View {
        let shown = shownPresence
        if let search = shownList {
            RecordingSearchView(
                model: search,
                onOpenEvent: shown == .connected ? openEventOfRecording : nil,
                notice: shown == .connected ? nil : AnyView(connectNotice))
        } else if shown == .connected, let vm = appState.calendarViewModel {
            HStack(spacing: 0) { scheduleAndDetail(vm) }
        } else {
            VStack(spacing: 0) {
                MeetingsHeader(search: nil)
                if showsConnectScreen {
                    connectScreen
                } else if shown == .checkFailed, !isCheckingAgain {
                    MeetingsMessage(
                        title: "Couldn't check your calendars", button: "Try again", action: checkAgain
                    ) { EmptyView() }
                } else {
                    MeetingsMessage(title: "Checking your calendars…") { ProgressView().controlSize(.small) }
                }
            }
        }
    }

    /// The recordings, when they stand in place of the schedule. A list not yet
    /// read, or not readable, says so itself: it is never "no recordings".
    private var shownList: RecordingSearchModel? {
        guard let search = appState.recordingSearch else { return nil }
        switch shownPresence {
        case .connected: return search.isOpen && appState.calendarViewModel != nil ? search : nil
        case .none: return showsConnectScreen ? nil : search
        case .checking, .checkFailed: return nil
        }
    }

    /// Nothing to show without a calendar: no recordings, or no workspace yet.
    private var showsConnectScreen: Bool {
        guard appState.databaseManager != nil else { return true }
        // The last calendar went: `follow` first has the recordings read again.
        guard appState.calendarPresence != .connected else { return false }
        return shownPresence == .none && appState.recordingSearch?.hasRecordings == false
    }

    private func checkAgain() {
        isCheckingAgain = true
        Task {
            await refreshSyncHealth()
            isCheckingAgain = false
        }
    }

    /// The list refreshes itself while it is on screen. Behind the connect
    /// screen nobody else would see the first recording.
    private func refreshHiddenList() {
        guard showsConnectScreen, let search = appState.recordingSearch else { return }
        Task { await search.refresh(quietly: true) }
    }

    /// What the schedule is built from changed.
    private var scheduleUpdates: some ViewModifier {
        ScheduleUpdates(
            savedTick: appState.meetingRecorderCenter.savedTick,
            writeTick: appState.recordingSearch?.writeTick ?? 0,
            days: appState.calendarViewModel?.dailyEvents ?? [],
            recordings: recordings,
            isSearchOpen: appState.recordingSearch?.isOpen ?? false,
            recordingsChanged: {
                loadRecordings()
                refreshHiddenList()
            },
            rebuild: { if let vm = appState.calendarViewModel { rebuildSections(vm) } },
            // The schedule is built anew when it returns, so it lands on Today again.
            searchOpened: { didAutoScrollToToday = false })
    }

    /// Where Calendar shows a waiting Google sign-in (#2132 G3/G4).
    enum SignInWaitSpot: Equatable {
        /// No sign-in runs.
        case none
        /// The account-error banner (or screen) of the account it signs in.
        case account
        /// The line at the top: a section-level or legacy sign-in, or one for
        /// an account no banner shows.
        case top
    }

    /// Pure: where `signIn` waits, given the banner `health` shows.
    static func signInWaitSpot(_ signIn: GoogleAccountsViewModel.SignInPlace?, health: CalendarSyncHealth) -> SignInWaitSpot {
        guard let signIn else { return .none }
        if case .accountError(let account) = health, signIn == .account(account.id) { return .account }
        return .top
    }

    /// Pure: a failed Google sign-in's error shows at the top unless the
    /// account-error banner (or screen), which shows that error, is up.
    static func showsSignInFailureAtTop(_ failed: GoogleAccountsViewModel.SignInPlace?, health: CalendarSyncHealth) -> Bool {
        guard failed != nil else { return false }
        if case .accountError = health { return false }
        return true
    }

    private var signInWaitSpot: SignInWaitSpot {
        Self.signInWaitSpot(appState.googleAccountsViewModel?.signIn, health: syncHealth)
    }

    /// G4 (#2132): a Google sign-in no account banner carries waits at the
    /// top; when it fails, its error stays there (the banner shows its own).
    @ViewBuilder
    private func topSignInLine(_ vm: GoogleAccountsViewModel) -> some View {
        if signInWaitSpot == .top || Self.showsSignInFailureAtTop(vm.failedSignIn, health: syncHealth) {
            Group {
                if signInWaitSpot == .top {
                    signInWaitLine(vm)
                } else if let error = vm.error {
                    Text(error)
                        .font(.caption)
                        .foregroundStyle(Tone.error)
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
            .padding(Spacing.cozy)
            .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.row))
            .padding(.horizontal)
            .padding(.top, Spacing.medium)
        }
    }

    private func signInWaitLine(_ vm: GoogleAccountsViewModel) -> some View {
        let copy = SignInWaitCopy.google
        return SignInWaitLine(line: copy.line, hint: copy.hint, cancelTitle: copy.cancelTitle) { vm.cancelConnect() }
    }

    private func refreshSyncHealth() async {
        // Both sources of `presence`, so a calendar connected or removed
        // anywhere, and a read that failed, change the screen.
        await google.calendar.checkStatusAsync()
        await appState.calendarAccountsViewModel?.refreshAsync()
        guard let db = appState.databaseManager else { return }
        let number = reads.health.begin()
        do {
            let (accounts, counts) = try await db.dbPool.read { conn in
                (try GoogleAccountQueries.fetchAll(conn), try CalendarQueries.calendarCountsBySource(conn))
            }
            guard reads.health.end(number) else { return }
            let daemonRunning = DaemonManager.checkActiveWorkspaceDaemonRunning()
            let health = CalendarSyncHealth.evaluate(
                accounts: accounts,
                hasCalDAVSource: appState.calendarAccountsViewModel?.accounts.contains { $0.isOK } ?? false,
                // An unreadable config.yaml says nothing about the switch —
                // never diagnose (and offer to "fix") a switch we cannot read.
                syncSwitchOn: !ConfigService().calendarSyncReadsOff,
                googleCalendarCount: counts.google,
                calDAVCalendarCount: counts.calDAV,
                daemonRunning: daemonRunning
            )
            // An action's error belongs to the state it was raised in.
            if health != syncHealth { syncHealthError = nil }
            syncHealth = health
            syncHealthReadFailed = false
        } catch {
            // The tab was left while it read: no failure.
            guard !Task.isCancelled, reads.health.end(number) else { return }
            // Keep the last known state; log once per failure streak, not
            // every 15 s.
            if !syncHealthReadFailed {
                NSLog("CalendarEventsView: calendar sync health read failed: %@", error.localizedDescription)
            }
            syncHealthReadFailed = true
        }
    }

    /// The fix for an install connected before the CLI turned the switch on
    /// itself: write `calendar.enabled`, then restart the daemon so it wires
    /// the calendar syncer and syncs it right at startup.
    private func turnOnCalendarSync() async {
        do {
            try ConfigService().turnOnCalendarSync()
        } catch {
            syncHealthError = "Couldn't turn calendar sync on: \(error.localizedDescription)"
            return
        }
        await restartSync()
    }

    /// Restarts the daemon on the app's start queue. A failure goes to the
    /// app-wide banner only (one message, cleared by a successful restart,
    /// its Retry restarts); a success clears it.
    private func restartSync() async {
        isRestartingSync = true
        defer { isRestartingSync = false }
        do {
            try await appState.restartOnChain(appState.daemonControl)
        } catch {
            NSLog("CalendarEventsView: sync restart failed: %@", error.localizedDescription)
            appState.daemonStartFailure = AppState.daemonRestartFailureText(error)
        }
        await refreshSyncHealth()
    }

    /// Resolves a `MeetingSelection` (row tap, deep link) to its
    /// `MeetingListEntry` in the currently built `sections` — nil once the
    /// entry has scrolled out of the window or was pruned (e.g. a stale
    /// deep-link target after a reload). Pure/static for direct unit testing.
    static func entry(for selection: MeetingSelection, in sections: [MeetingDaySection]) -> MeetingListEntry? {
        for section in sections {
            if let match = section.entries.first(where: { $0.id == selection }) {
                return match
            }
        }
        return nil
    }

    /// Selection resulting from a row tap: tapping the already-selected row
    /// deselects it (closing the detail pane), any other row selects it.
    static func toggledSelection(current: MeetingSelection?, tapped: MeetingSelection) -> MeetingSelection? {
        current == tapped ? nil : tapped
    }

    /// Selection once a recording deleted from the pane of `deletedFrom` is
    /// gone: the pane closes only when it is still the one on screen — the
    /// delete lands after its write, and the owner may have opened another
    /// meeting meanwhile.
    static func selectionAfterDelete(current: MeetingSelection?, deletedFrom: MeetingSelection) -> MeetingSelection? {
        current == deletedFrom ? nil : current
    }

    private func selectRow(_ tapped: MeetingSelection) {
        selectedMeeting = Self.toggledSelection(current: selectedMeeting, tapped: tapped)
    }

    /// Recording→event deep link ("Linked to:" header tap). The linked event
    /// may be outside the default today..+7d window in EITHER direction —
    /// sync retains ~24h back and calendar.sync_days_ahead is configurable —
    /// so first pin its day into the rendered window (synchronous reload),
    /// then select the event and scroll it into view.
    private func openLinkedEvent(_ link: CalendarQueries.EventLink, in vm: CalendarViewModel) {
        if let start = link.startDate {
            vm.ensureVisible(date: start)
        }
        // An all-day event renders inside a collapsed chip — expand its day
        // too, or the row would stay hidden.
        if let day = vm.dailyEvents.first(where: { day in
            day.events.contains { $0.id == link.id && $0.isAllDay }
        }) {
            expandedAllDayDates.insert(day.id)
        }
        withAnimation(.easeInOut(duration: 0.15)) {
            selectedMeeting = .event(link.id)
        }
        scrollTargetEventID = link.id
    }

    /// Opens an event from outside the schedule (the search, Home): the search
    /// closes. It supersedes the Today landing, as the scroll's own deep link does.
    private func showEvent(_ link: CalendarQueries.EventLink, in vm: CalendarViewModel) {
        eventLinkError = nil
        appState.recordingSearch?.close()
        didAutoScrollToToday = true
        openLinkedEvent(link, in: vm)
    }

    /// Home's Next meeting deep link (`AppState.navigateToCalendarEvent`):
    /// cleared on first sight. Only its id is known; an event that cannot be
    /// opened is said on screen, and the search stays as it is.
    private func openPendingEvent(in vm: CalendarViewModel) {
        guard let eventID = appState.pendingCalendarEventID else { return }
        appState.pendingCalendarEventID = nil
        // The newer link wins over a recording's event that is still being read.
        reads.openingEvent += 1
        guard let db = appState.databaseManager else {
            NSLog("CalendarEventsView: deep-linked event %@ dropped: no database", eventID)
            eventLinkError = Self.eventLinkFailedText
            return
        }
        showEvent(eventID, read: Result { try db.dbPool.read { try CalendarQueries.fetchEventLink($0, id: eventID) } }, in: vm)
    }

    /// "Linked to:" in a recording of the search. Its screen read the event once,
    /// and a sync may have removed it since: it is read again before the search
    /// closes. An answer that comes after the owner went on changes nothing.
    private func openEventOfRecording(_ link: CalendarQueries.EventLink) {
        guard let pool = appState.databaseManager?.dbPool, let vm = appState.calendarViewModel,
              let search = appState.recordingSearch, let recordingID = search.openRecordingID else { return }
        reads.openingEvent += 1
        let number = reads.openingEvent
        Task {
            let read: Result<CalendarQueries.EventLink?, Error>
            do { read = .success(try await readEventLink(pool, link.id)) } catch { read = .failure(error) }
            guard number == reads.openingEvent, presence == .connected,
                  search.isOpen, search.openRecordingID == recordingID else { return }
            showEvent(link.id, read: read, in: vm)
        }
    }

    private func showEvent(_ id: String, read: Result<CalendarQueries.EventLink?, Error>, in vm: CalendarViewModel) {
        switch read {
        case .success(let link?):
            showEvent(link, in: vm)
        case .success(nil):
            NSLog("CalendarEventsView: event %@ is gone", id)
            eventLinkError = "This event is no longer in your calendar."
        case .failure(let error):
            NSLog("CalendarEventsView: event %@ read failed: %@", id, "\(error)")
            eventLinkError = Self.eventLinkFailedText
        }
    }

    private static let eventLinkFailedText = "Couldn't open the event."

    // MARK: - Split view

    private func loadSchedule(_ vm: CalendarViewModel) {
        vm.loadEvents()
        loadRecordings()
        // Explicit build, not left to `ScheduleUpdates`: `vm` is a shared,
        // already-loaded `@Observable` (its `init` eagerly calls
        // `loadEvents()`), so `vm.loadEvents()` here can be a same-value no-op
        // that never changes `dailyEvents` — and a workspace with events but
        // zero recordings ever made would likewise never change `recordings`
        // (`[] == []`). Sections must exist on first appearance regardless.
        rebuildSections(vm)
    }

    @ViewBuilder
    private func scheduleAndDetail(_ vm: CalendarViewModel) -> some View {
        meetingsList
            .frame(minWidth: 300, idealWidth: 350)

        if let selected = selectedMeeting, let entry = Self.entry(for: selected, in: sections) {
            Divider()
            MeetingDetailView(
                entry: entry,
                userNotes: $userNotes,
                onDeleted: { handleRecordingDeleted(from: selected) },
                onChanged: loadRecordings,
                onClose: { selectedMeeting = nil },
                onOpenEvent: { link in openLinkedEvent(link, in: vm) }
            )
            // Recreates the pane per entry — the detail view's @State
            // (`selectedRecordingID`, `descriptionExpanded`) relies on
            // this wrapper for its reset-on-switch semantics.
            .id(entry.id)
            .frame(minWidth: 400, idealWidth: 500)
            .transition(.move(edge: .trailing).combined(with: .opacity))
        }
    }

    private func handleRecordingDeleted(from pane: MeetingSelection) {
        selectedMeeting = Self.selectionAfterDelete(current: selectedMeeting, deletedFrom: pane)
        loadRecordings()
    }

    /// For the schedule: without a calendar the list reads its own.
    private func loadRecordings() {
        guard appState.calendarPresence == .connected, let db = appState.databaseManager else { return }
        do {
            recordings = try db.dbPool.read { conn in
                try MeetingTranscriptQueries.fetchRecordingList(conn)
            }
        } catch {
            // Render-nothing on failure, but never silently: an empty list and
            // a failed read must be distinguishable in the logs.
            print("CalendarEventsView recordings load failed: \(error)")
        }
    }

    private func rebuildSections(_ vm: CalendarViewModel) {
        sections = MeetingListBuilder.build(
            days: vm.dailyEvents, recordings: recordings, now: Date(), calendar: .current)
    }

    // MARK: - Meetings List

    private var meetingsList: some View {
        // Header pinned OUTSIDE the scroll content: the Today landing scrolls
        // the list past its top, so an in-scroll header would hide the only
        // ad-hoc Record affordance until the user scrolls all the way back up.
        VStack(spacing: 0) {
            MeetingsHeader(search: appState.recordingSearch)
            syncHealthBanner
            scrollableSections
        }
    }

    private var scrollableSections: some View {
        ScrollViewReader { proxy in
            // GeometryReader supplies the viewport height for the marker
            // visibility check — the app targets macOS 14, so the macOS 15+
            // onScrollGeometryChange APIs are off the table.
            GeometryReader { viewport in
                ScrollView {
                    VStack(alignment: .leading, spacing: 20) {
                        ForEach(sections) { section in
                            daySection(section)
                                .id(section.id)
                        }

                        if sections.isEmpty {
                            emptyState
                        }
                    }
                    .padding()
                }
                .coordinateSpace(name: Self.meetingsScrollSpace)
                .onPreferenceChange(NowLineFramePreferenceKey.self) { frame in
                    lastNowLineFrame.value = frame
                    updateNowLineVisibility(viewportHeight: viewport.size.height)
                }
                // The classification depends on TWO inputs; a height-only
                // resize keeps the marker frame byte-identical in the scroll
                // space, so the preference alone would go stale.
                .onChange(of: viewport.size.height) { _, height in
                    updateNowLineVisibility(viewportHeight: height)
                }
                .overlay(alignment: .bottom) {
                    jumpToNowButton(proxy: proxy)
                }
                // Deep-link scroll wins when a target is set (before this view
                // first appears); otherwise land on "Today" past the history days.
                .onAppear {
                    if scrollTargetEventID != nil {
                        // A deep link supersedes the Today landing for this
                        // appearance — consume the latch so the retrigger
                        // below can never fight the deep-link scroll.
                        didAutoScrollToToday = true
                        scrollToTargetIfNeeded(proxy)
                    } else {
                        autoScrollToTodayOnce(proxy)
                    }
                }
                // SwiftUI defines no order between this ScrollView's .onAppear
                // and the parent HStack's (which builds `sections`): on a
                // first render `sections` can still be empty here, so re-arm
                // the one-shot Today landing for the empty→populated
                // transition.
                .onChange(of: sections) { _, _ in autoScrollToTodayOnce(proxy) }
                .onChange(of: scrollTargetEventID) { _, _ in scrollToTargetIfNeeded(proxy) }
            }
        }
    }

    private func scrollToTargetIfNeeded(_ proxy: ScrollViewProxy) {
        guard let target = scrollTargetEventID else { return }
        scrollTargetEventID = nil
        // Same hazard as the Today landing below: for an out-of-window event
        // `openLinkedEvent` pins the day via a synchronous reload, so this
        // fires in the transaction that first materializes the target row —
        // its `.id` isn't laid out yet and `scrollTo` would silently no-op.
        // The guard/consume stays synchronous; only the scroll defers.
        DispatchQueue.main.async {
            withAnimation(.easeInOut(duration: 0.2)) {
                proxy.scrollTo(target, anchor: .center)
            }
        }
    }

    /// One-shot Today landing: runs on the first non-empty `sections`,
    /// whether that happens before or after this view's `.onAppear`.
    private func autoScrollToTodayOnce(_ proxy: ScrollViewProxy) {
        guard !didAutoScrollToToday, !sections.isEmpty else { return }
        didAutoScrollToToday = true
        // The empty→populated `.onChange(of: sections)` fires in the same
        // transaction that first materializes the day rows and the now-line —
        // their `.id`s aren't laid out yet, and `scrollTo` against an
        // unregistered id is a silent no-op. Land after the layout commits.
        DispatchQueue.main.async { scrollToToday(proxy) }
    }

    /// With past days in the list, land on the now-line when today has a
    /// section (the marker always renders inside it), so the viewport opens
    /// at the current time instead of the morning's past meetings. Without a
    /// today section fall back to `todayScrollTarget`: the first future day,
    /// or the LAST section when the window holds only history.
    private func scrollToToday(_ proxy: ScrollViewProxy) {
        let today = Calendar.current.startOfDay(for: Date())
        switch Self.initialScrollTarget(in: sections, today: today) {
        case .nowLine:
            proxy.scrollTo(NowLine.nowLineID, anchor: .center)
        case .day(let target):
            proxy.scrollTo(target, anchor: .top)
        case nil:
            break
        }
    }

    /// Where the one-shot landing goes (pure — unit-tested directly, the
    /// `todayScrollTarget` pattern): the now-line when today has a section,
    /// else the `todayScrollTarget` fallback day, nil on an empty list.
    enum InitialScrollTarget: Equatable {
        case nowLine
        case day(Date)
    }

    static func initialScrollTarget(in sections: [MeetingDaySection], today: Date) -> InitialScrollTarget? {
        if sections.contains(where: { $0.id == today }) { return .nowLine }
        return todayScrollTarget(in: sections, today: today).map { .day($0) }
    }

    /// Pure target selection for the Today landing (testable without a view):
    /// the first section at/after `today`, else the last (most recent past)
    /// section — a window with no events ahead and nothing recorded today has
    /// no today-or-future section (`CalendarViewModel.loadEvents` emits only
    /// non-empty days), and resting at the natural list top would open on the
    /// OLDEST history day under the chronological ordering.
    static func todayScrollTarget(in sections: [MeetingDaySection], today: Date) -> Date? {
        sections.first { $0.id >= today }?.id ?? sections.last?.id
    }

    // MARK: - Day Section

    private func daySection(_ section: MeetingDaySection) -> some View {
        let cal = Calendar.current
        let isToday = cal.isDateInToday(section.id)
        let isPast = section.id < cal.startOfDay(for: Date())
        let allDayEvents: [CalendarEvent] = section.entries.compactMap { entry in
            guard case let .event(event, _) = entry.kind, event.isAllDay else { return nil }
            return event
        }
        let timedEntries = section.entries.filter { entry in
            if case let .event(event, _) = entry.kind { return !event.isAllDay }
            return true
        }

        return VStack(alignment: .leading, spacing: 8) {
            Text(section.label)
                .font(.headline)
                .foregroundStyle(isToday ? .primary : .secondary)

            if !allDayEvents.isEmpty {
                allDayChip(allDayEvents, date: section.id)
            }

            if isToday {
                // Only the Today section ticks: TimelineView recomputes the
                // marker's label and position once a minute.
                TimelineView(.everyMinute) { context in
                    timedRowsWithNowLine(timedEntries, now: context.date)
                }
            } else {
                ForEach(timedEntries) { entry in
                    entryRow(entry)
                }
            }
        }
        // Past days are browsable history, visually receded. Edge: a
        // cross-midnight meeting still running lands in a dimmed past
        // section WITH the green now-highlight — accepted cosmetic quirk.
        .opacity(isPast ? 0.55 : 1)
    }

    // MARK: - Now Line

    private static let meetingsScrollSpace = "meetings-scroll"

    private static let nowLineTimeFormatter: DateFormatter = {
        let fmt = DateFormatter()
        fmt.dateFormat = "HH:mm"
        return fmt
    }()

    /// Today's timed rows with the red now-line marker inserted at
    /// `NowLine.nowLineIndex` — before the first not-yet-started row, or
    /// after the last one when everything has started. Rendered from
    /// `NowLine.rows`, the single insertion site.
    private func timedRowsWithNowLine(_ entries: [MeetingListEntry], now: Date) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            ForEach(NowLine.rows(entries: entries, now: now)) { row in
                switch row {
                case .entry(let entry):
                    entryRow(entry)
                case .nowLine:
                    nowLineRow(now: now)
                }
            }
        }
    }

    private func nowLineRow(now: Date) -> some View {
        HStack(spacing: 6) {
            Circle()
                .fill(.red)
                .frame(width: 6, height: 6)
            Text(Self.nowLineTimeFormatter.string(from: now))
                .font(.caption2)
                .fontWeight(.medium)
                .foregroundStyle(.red)
            Rectangle()
                .fill(.red)
                .frame(height: 1.5)
        }
        // Publish the marker's frame in the scroll view's coordinate space so
        // the floating "Now" button knows when it is off-screen (preference
        // key instead of the macOS 15+ scroll-visibility APIs).
        .background(
            GeometryReader { geo in
                Color.clear.preference(
                    key: NowLineFramePreferenceKey.self,
                    value: geo.frame(in: .named(Self.meetingsScrollSpace))
                )
            }
        )
        .id(NowLine.nowLineID)
    }

    private func updateNowLineVisibility(viewportHeight: CGFloat) {
        let visibility = NowLine.visibility(
            frame: lastNowLineFrame.value, viewportHeight: viewportHeight
        )
        if visibility != nowLineVisibility {
            nowLineVisibility = visibility
        }
    }

    /// Floating jump-to-now capsule, shown only while the marker exists and
    /// sits outside the viewport.
    @ViewBuilder
    private func jumpToNowButton(proxy: ScrollViewProxy) -> some View {
        if let arrow = nowLineVisibility?.jumpArrowSymbol {
            Button {
                withAnimation(.easeInOut(duration: 0.25)) {
                    proxy.scrollTo(NowLine.nowLineID, anchor: .center)
                }
            } label: {
                // Styling lives on the Label (the allDayChip pattern) so the
                // whole painted capsule is clickable with .buttonStyle(.plain).
                Label("Now", systemImage: arrow)
                    .font(.caption)
                    .fontWeight(.medium)
                    .foregroundStyle(.white)
                    .padding(.horizontal, 10)
                    .padding(.vertical, 5)
                    .background(.red, in: Capsule())
            }
            .buttonStyle(.plain)
            .shadow(color: .black.opacity(0.2), radius: 3, y: 1)
            .padding(.bottom, 12)
        }
    }

    // MARK: - All-Day Chip

    private func allDayChip(_ events: [CalendarEvent], date: Date) -> some View {
        let isExpanded = expandedAllDayDates.contains(date)
        let previewTitles = events.prefix(3).map(\.title).joined(separator: " · ")
        let extra = events.count - min(3, events.count)
        let preview = extra > 0 ? "\(previewTitles) · +\(extra)" : previewTitles

        return VStack(alignment: .leading, spacing: 6) {
            Button {
                withAnimation(.easeInOut(duration: 0.2)) {
                    if isExpanded {
                        expandedAllDayDates.remove(date)
                    } else {
                        expandedAllDayDates.insert(date)
                    }
                }
            } label: {
                HStack(spacing: 6) {
                    Image(systemName: "sun.horizon")
                        .font(.caption2)
                        .foregroundStyle(.tertiary)
                    Text("\(events.count) all-day")
                        .font(.caption)
                        .fontWeight(.medium)
                        .foregroundStyle(.secondary)
                    Text("·")
                        .font(.caption)
                        .foregroundStyle(.tertiary)
                    Text(preview)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                    Spacer(minLength: 4)
                    Image(systemName: isExpanded ? "chevron.down" : "chevron.right")
                        .font(.caption2)
                        .foregroundStyle(.tertiary)
                }
                .padding(.horizontal, 10)
                .padding(.vertical, 5)
                .background(Color.secondary.opacity(0.08), in: Capsule())
            }
            .buttonStyle(.plain)
            .help(events.map(\.title).joined(separator: "\n"))

            if isExpanded {
                VStack(alignment: .leading, spacing: 2) {
                    ForEach(events) { event in
                        HStack(spacing: 6) {
                            Circle()
                                .fill(.secondary.opacity(0.3))
                                .frame(width: 6, height: 6)
                            Text(event.title)
                                .font(.caption)
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                        }
                        .padding(.leading, 12)
                        .contentShape(Rectangle())
                        .onTapGesture {
                            selectRow(.event(event.id))
                        }
                        .id(event.id)
                    }
                }
                .padding(.top, 2)
            }
        }
    }

    // MARK: - Entry Row

    @ViewBuilder
    private func entryRow(_ entry: MeetingListEntry) -> some View {
        switch entry.kind {
        case let .event(event, folded):
            HStack {
                CalendarEventRow(event: event, recordingCount: folded.count)
                    .contentShape(Rectangle())
                    .onTapGesture { selectRow(entry.id) }

                if event.conferenceLink != nil, event.endDate > Date() {
                    joinButton(event)
                }
            }
            .id(event.id)
        case let .recording(item):
            MeetingRecordingRow(item: item, isSelected: selectedMeeting == entry.id)
                .contentShape(Rectangle())
                .onTapGesture { selectRow(entry.id) }
                .id(item.id)
        }
    }

    // MARK: - Join Button

    /// Opens the event's conference link and (per the "Auto-record on join"
    /// setting) starts an event-linked recording via the shared
    /// `JoinMeetingAction`. Prominent while the meeting is imminent/ongoing.
    @ViewBuilder
    private func joinButton(_ event: CalendarEvent) -> some View {
        JoinButton(event: event,
                   center: appState.meetingRecorderCenter,
                   prominent: event.isUpcoming || event.isHappeningNow)
    }

    /// No calendar connected: the shared empty state (Connect → Settings),
    /// with the in-place Google / CalDAV connect options kept inside.
    static func notConnectedState<Options: View>(
        context: EmptyStateContext, @ViewBuilder connectOptions: () -> Options
    ) -> some View {
        TabEmptyState(.calendar, context: context, extra: connectOptions)
    }

    /// Nothing in the list: with synced events that is just nothing upcoming;
    /// before any event is synced, the shared empty state.
    static func noEventsState(context: EmptyStateContext) -> some View {
        ContentAwareEmptyState(.calendar, context: context) {
            VStack(spacing: 8) {
                Image(systemName: "calendar.badge.checkmark")
                    .font(.largeTitle)
                    .foregroundStyle(.secondary)
                Text("No upcoming events")
                    .font(.callout)
                    .foregroundStyle(.secondary)
            }
            .frame(maxWidth: .infinity)
            .padding(.top, 40)
        }
    }

    // MARK: - Sync health

    @ViewBuilder
    private var syncHealthBanner: some View {
        switch syncHealth {
        case .ok, .awaitingFirstSync:
            // A failed restart shows on the app-wide banner, with its Retry.
            if syncHealth == .awaitingFirstSync {
                healthBanner(icon: nil, text: "Syncing your calendar — events appear within a minute.", error: nil) {
                    EmptyView()
                }
            }
        case .syncOff:
            healthBanner(
                icon: "exclamationmark.triangle",
                text: "Calendar sync is off — your Google Calendar is connected, but Watchtower isn't syncing it.",
                error: syncHealthError
            ) {
                syncButton("Turn On Calendar Sync") { await turnOnCalendarSync() }
            }
        case .accountError(let account):
            healthBanner(
                icon: "exclamationmark.triangle",
                text: accountErrorText(account),
                error: appState.googleAccountsViewModel?.error,
                signInWait: signInWaitSpot == .account ? appState.googleAccountsViewModel : nil
            ) {
                reconnectButton(account)
            }
        case .daemonStopped:
            // The app-wide banner says the daemon isn't running (or why it
            // did not restart) and starts it: one message, one control.
            EmptyView()
        }
    }

    @ViewBuilder
    private func syncButton(_ title: String, action: @escaping () async -> Void) -> some View {
        if isRestartingSync {
            ProgressView().controlSize(.small)
        } else {
            Button(title) { Task { await action() } }
        }
    }

    private func healthBanner<Action: View>(
        icon: String?,
        text: String,
        error: String?,
        signInWait: GoogleAccountsViewModel? = nil,
        @ViewBuilder action: () -> Action
    ) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                if let icon {
                    Image(systemName: icon).foregroundStyle(.orange)
                } else {
                    ProgressView().controlSize(.small)
                }
                Text(text)
                    .font(.callout)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 0)
                action()
            }
            if let signInWait {
                // G3 (#2132): its Reconnect waits on the browser.
                signInWaitLine(signInWait)
            }
            if let error {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(.red)
            }
        }
        .padding(10)
        .background(.quaternary.opacity(0.5), in: RoundedRectangle(cornerRadius: 8))
        .padding(.horizontal)
        .padding(.bottom, 8)
    }

    private func accountErrorText(_ account: GoogleAccount) -> String {
        let reason = account.error.isEmpty ? "" : ": \(account.error)"
        return "Google Calendar for \(account.displayName) can't sync\(reason). Reconnect if it keeps failing."
    }

    /// Reconnect, gone while its own sign-in waits (the waiting line has the
    /// Cancel) and disabled while another Google sign-in or command runs.
    @ViewBuilder
    private func reconnectButton(_ account: GoogleAccount) -> some View {
        if signInWaitSpot != .account {
            Button("Reconnect") {
                appState.googleAccountsViewModel?.relogin(account, daemonPolicy: appState.accountDaemonPolicy)
            }
            .disabled(appState.googleAccountsViewModel?.isConnecting == true || google.isRunning)
        }
    }

    // MARK: - Empty

    private var emptyState: some View {
        Self.noEventsState(context: appState.emptyStateContext)
    }

    @ViewBuilder
    private var connectScreen: some View {
        if case .accountError(let account) = syncHealth {
            accountErrorView(account)
        } else {
            Self.notConnectedState(context: appState.emptyStateContext) {
                connectOptions
            }
        }
    }

    /// Over the recordings without a calendar: why there is none, or how to get one.
    /// A sign-in the tab started keeps its progress and Cancel, and then its error.
    @ViewBuilder
    private var connectNotice: some View {
        if case .accountError = syncHealth, !google.isRunning {
            VStack(alignment: .leading, spacing: 0) {
                syncHealthBanner
                if let error = google.error {
                    Text(error)
                        .font(.caption)
                        .foregroundStyle(Tone.error)
                        .fixedSize(horizontal: false, vertical: true)
                        .padding([.horizontal, .bottom], Spacing.cozy)
                }
            }
        } else {
            CalendarConnectLine(
                isConnecting: google.isRunning,
                error: google.error,
                isGoogleBusy: appState.googleAccountsViewModel?.isConnecting == true,
                onConnectGoogle: connectGoogle,
                onAddCalendar: { showAddCalendarAccountSheet = true },
                onCancel: google.cancel)
        }
    }

    private func connectGoogle() {
        google.includeGmail = false
        google.includeCalendar = true
        google.connect()
    }

    /// The Google account behind the calendar needs a reconnect: say so,
    /// with Reconnect first and the other connect options below.
    private func accountErrorView(_ account: GoogleAccount) -> some View {
        VStack(spacing: 14) {
            Image(systemName: "calendar.badge.exclamationmark")
                .font(.largeTitle)
                .foregroundStyle(.secondary)
            Text("Google Calendar can't sync")
                .font(.headline)
            Text(accountErrorText(account))
                .font(.callout)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
                .padding(.horizontal)
            if signInWaitSpot == .account, let vm = appState.googleAccountsViewModel {
                signInWaitLine(vm)
                    .frame(maxWidth: PaneWidth.narrowPage)
                    .padding(.horizontal)
            } else {
                reconnectButton(account)
                    .controlSize(.large)
            }
            if let err = appState.googleAccountsViewModel?.error {
                Text(err)
                    .font(.caption)
                    .foregroundStyle(.red)
            }
            Text("Or connect another calendar:")
                .font(.caption)
                .foregroundStyle(.secondary)
                .padding(.top, 8)
            connectOptions
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    private var connectOptions: some View {
        VStack(spacing: 14) {
            if google.isRunning {
                ProgressView("Connecting Google...")
                    .padding(.top, 4)
                Button("Cancel") {
                    google.cancel()
                }
                .buttonStyle(.plain)
                .foregroundStyle(.secondary)
            } else {
                // Two equally-visible paths — a barely-there caption link is
                // not discoverable enough for the primary alternative.
                Button(action: connectGoogle) {
                    Label("Connect Google Calendar", systemImage: "calendar.badge.plus")
                        .frame(width: 280)
                }
                .buttonStyle(.borderedProminent)
                .controlSize(.large)
                .padding(.top, 4)
                // One Google sign-in at a time: not beside the accounts model's (#2132 G4).
                .disabled(appState.googleAccountsViewModel?.isConnecting == true)

                Button {
                    showAddCalendarAccountSheet = true
                } label: {
                    Label("Connect iCloud / CalDAV / ICS calendar", systemImage: "link.badge.plus")
                        .frame(width: 280)
                }
                .buttonStyle(.bordered)
                .controlSize(.large)
            }

            if let err = google.error {
                Text(err)
                    .font(.caption)
                    .foregroundStyle(.red)
            }

            Button("Add an IMAP or Outlook mailbox instead…") {
                showAddEmailAccountSheet = true
            }
            .buttonStyle(.plain)
            .font(.caption)
            .foregroundStyle(.secondary)
            .padding(.top, 12)
        }
    }
}
