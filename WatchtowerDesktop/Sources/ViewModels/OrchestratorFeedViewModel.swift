import Foundation
import GRDB
import Observation
import WatchtowerCore
import WatchtowerInterface

/// One day of the project console's feed (spec 2026-12-09 §4.2): today
/// starts open, every earlier day folded into its summary line.
struct OrchestratorFeedDay: Identifiable, Equatable {
    /// The day's local midnight.
    let id: Date
    /// "Today", "Yesterday" or the date.
    let title: String
    /// "14 events, 3 messages".
    let summary: String
    let entries: [OrchestratorFeedEntry]
    /// Action rows whose chat was cleared: folded under "Earlier actions (chat cleared)".
    let cleared: [OrchestratorFeedEntry]
    let isExpanded: Bool
    /// What a folded day still shows: an open Confirm card.
    let pinned: [OrchestratorFeedEntry]

    /// "Yesterday · 14 events, 3 messages", the folded day's line.
    var foldedLine: String { "\(title) · \(summary)" }
}

/// An action row as its feed line draws it (spec §4.2 "Action line").
struct OrchestratorActionLine: Equatable {
    enum Mark: Equatable { case done, refused, failed, queued, confirm }
    enum Undo: Equatable {
        /// No undo link.
        case none
        case available
        /// Pressed; the tower's answer has not come back.
        case undoing
        /// Undone already (the stored `undone_at`).
        case undone
    }

    let mark: Mark
    /// The bold verb phrase.
    let text: String
    /// A refusal's or failure's reason, an interrupted call's state now.
    let detail: String?
    /// A setup edit's one-line diff (result_json `diff`).
    let diff: String?
    /// "Open #62".
    let session: Int64?
    let undo: Undo
    /// The undo's own answer this run (Go's line, e.g. "changed after — not undone").
    let undoNote: String?
    /// A refusal that points at a place: `setup_card` or `project_setup`.
    let opens: String?

    var symbol: String {
        switch mark {
        case .done: "✓"
        case .refused: "⊘"
        case .failed: "✗"
        case .queued: "…"
        case .confirm: "?"
        }
    }

    /// A stored `undone_at` with no answer of this run to show (reopened,
    /// or undone from the phone). Derived copy: the spec has no word for it.
    var undoneMark: String? { undo == .undone && undoNote == nil ? "Undone" : nil }

    /// No action line offers Try again (D19: an interrupted call shows the
    /// state now; the owner asks again in the chat).
    var offersTryAgain: Bool { false }
}

/// The Now card (spec §4.2, §6.4, §7): always on top, Refresh included,
/// even before the first paragraph was built.
struct OrchestratorNowCard: Equatable {
    /// Empty before the first build (or when it failed before any body).
    let body: String
    /// "Now · 14:02, after #58 finished".
    let header: String
    /// The line under the body (§7 "Now build"): the last build failed
    /// ("Summary from 14:02 — could not refresh (…). The feed below is
    /// live.") or background AI is paused ("paused — Refresh to update").
    let banner: String?
    /// The banner is a failure (drawn as a warning), not the paused line.
    let bannerIsError: Bool
}

/// A session group (spec §4.2 "Session group"): dot, `#id title`, one-line
/// summary, time span; expands to its items.
struct OrchestratorSessionGroup: Equatable {
    struct Item: Identifiable, Equatable {
        /// `source-id`: a twin item and a twin decision may share an id.
        let id: String
        let item: OrchestratorWatchmanItem
        /// "parked — merging into main is yours"; nil = not parked.
        let parkedLine: String?
        /// The journal's state of a twin item (`source == "item"`): OK /
        /// Correct…, the correction's delivery, a relevance close's undo.
        let state: WatchmanJournalViewModel.FeedState?
    }

    let id: String
    let sessionID: Int64
    /// "#57 Invoice PDF layout".
    let title: String
    /// "Watchman decided 3 · 1 unsure", "parked — merging into main is yours".
    let summary: String
    /// "11:40–13:55", or one time.
    let span: String
    let parked: Bool
    let isExpanded: Bool
    let items: [Item]
}

/// The project console's feed, Now card, cards and composer state (spec
/// 2026-12-09 §4.2, plan task 12). Reads `OrchestratorFeedQueries`; every
/// gesture goes through an injected closure, so tests drive it without the
/// tower. OK / Correct… stay `WatchmanJournalViewModel`'s (WATCHMAN-03's
/// feedback write), scoped to this workbench; Confirm stays the chat's
/// `AgentActionFeed` (the shown args' digest), never `orchestrator.confirm`.
@MainActor @Observable
final class OrchestratorFeedViewModel {
    /// "Quote" on Watchman's replies: hands the text to the chat composer's quote batch (#3014 C2); nil until the
    /// chat's engine exists. Observed: the rows drawn before the engine loaded pick the handler up when it lands.
    private(set) var quote: ((String) -> Void)?

    /// Quote on a reply joins `chat`'s composer batch, when its surface takes quotes.
    func offerQuotes(to chat: EmbeddedChatEngine) {
        guard chat.spec.quotes else { return }
        quote = { [chat] in chat.addQuote($0) }
    }

    struct Snapshot: Equatable, Sendable {
        var entries: [OrchestratorFeedEntry]
        var now: OrchestratorNowRow?
        var conversationID: Int64?

        static let empty = Self(entries: [], now: nil, conversationID: nil)
    }

    struct Deps {
        var read: @Sendable (_ since: Date) async throws -> Snapshot
        var undo: @Sendable (_ actionID: Int64) async throws -> OrchestratorUndoResult
        var clear: @Sendable () async throws -> Void
        var refresh: @Sendable () async throws -> Void
        /// `watchman.merged`: I merged it / Check again (false), Settle anyway (true).
        var merged: @Sendable (_ itemID: Int64, _ anyway: Bool) async throws -> Void
        /// Whether the project has its own `auto_merge` (the setup card goes
        /// then): a database read, cheap enough for every reread.
        var mergeIsSet: @Sendable () async -> Bool
        /// The setup card holds a failed Save (`WatchmanProjectSetupModel.holdsFailedSave`).
        var setupHeld: @MainActor () -> Bool
        /// Coach Accept (true) / Decline (false); nil = done, else the reason.
        var coach: @MainActor (_ proposalID: Int64, _ accept: Bool) async -> String?
        /// Puts that session on screen, never resuming it.
        var openSession: @MainActor (_ sessionID: Int64) async -> SessionReveal
        var openProjectSetup: @MainActor () -> Void
        /// A turn of this chat runs: this Mac's own or another process's
        /// (the phone's, through the turn lock); `.unknown` when the lock could not be probed, which is no idle.
        var turnRuns: @MainActor (_ conversationID: Int64?) -> TurnProbe
        /// Background AI is paused.
        var backgroundPaused: @MainActor () -> Bool
        /// What interrupted actions left (Go's `AfterInterrupted`, through
        /// the tower's `orchestrator.feed`), by action id.
        var interrupted: @Sendable (_ since: Date) async throws -> [Int64: String]
        /// A stamp that moves on every commit to the database (any process);
        /// nil = unknown, read again.
        var changeStamp: @Sendable () async -> String?

        static var none: Self {
            Self(read: { _ in .empty }, undo: { _ in OrchestratorUndoResult(applied: false, text: "") },
                 clear: {}, refresh: {}, merged: { _, _ in }, mergeIsSet: { true }, setupHeld: { false }, coach: { _, _ in nil },
                 openSession: { _ in .shown }, openProjectSetup: {}, turnRuns: { _ in .idle },
                 backgroundPaused: { false }, interrupted: { _ in [:] }, changeStamp: { nil })
        }
    }

    static let composerPlaceholder = "Ask about the project, nudge a session, change the setup…"
    static let clearedTitle = "Earlier actions (chat cleared)"
    static let undoingText = "Undoing…"
    /// The mockup's interrupted line; what it left goes under it.
    static let interruptedText = "Interrupted — result unknown."
    /// Go's own words when what an interrupted call left cannot be read.
    static let interruptedUnreadable = "What it left could not be read"
    /// D16 / §6.4.
    static let pausedLine = "paused — Refresh to update"
    /// Derived (the spec names the case, §4.2, not its words).
    static func staleLine(_ time: String) -> String {
        "Summary from \(time) — the feed below has newer events. Refresh to update."
    }
    /// The app's words for a session that is gone (`showSession`).
    static let sessionGone = "That session no longer exists."
    /// How far back the feed reads.
    static let windowDays = 7

    let workbenchID: Int64
    let journal: WatchmanJournalViewModel
    let actions: AgentActionFeed

    private(set) var snapshot = Snapshot.empty
    /// The project has no own merge choice yet (or a refusal points at the card).
    private(set) var mergeMissing = false
    /// The card stays while its own failed Save is still to be read, even
    /// when part of that Save set who merges (it would unmount and drop it).
    var showsSetupCard: Bool { mergeMissing || deps.setupHeld() }
    /// Bumped by a refusal that opens the setup card: the view scrolls to it.
    private(set) var setupCardFocus = 0
    /// What the chat's turn probe found (`Deps.turnRuns`).
    enum TurnProbe: Equatable { case idle, running, unknown }

    private(set) var composerDisabled = false
    /// The last turn probe failed: whether a turn runs is unknown, so no partial reply is taken for one cut off.
    private var turnUnknown = false
    /// Partial replies this model saw while no turn ran: they were cut off,
    /// whatever turn starts next.
    private var settledPartials: Set<Int64> = []
    private(set) var loadError: String?
    /// Refresh's own failure, shown as the Now banner.
    private(set) var refreshError: String?
    private(set) var refreshing = false
    /// A line about the last gesture that went nowhere ("That session no longer exists.").
    private(set) var notice: String?
    private(set) var undoing: Set<Int64> = []
    private(set) var undoNotes: [Int64: String] = [:]
    /// An OK / Undo failure (or Undo's "nothing reopened"), by twin item:
    /// each press's own result, so overlapping presses never swap lines.
    /// It stays until the owner presses on the item again or the item
    /// itself changes; a reread for anything else keeps it.
    private(set) var itemErrors: [Int64: String] = [:]
    /// The item as it was when its line was set: its feed row and its
    /// journal state. A reread that finds it otherwise drops the line.
    @ObservationIgnored private var itemErrorBasis: [Int64: ItemBasis] = [:]

    private struct ItemBasis: Equatable {
        let item: OrchestratorWatchmanItem?
        let state: WatchmanJournalViewModel.FeedState?
    }
    private(set) var mergeErrors: [Int64: String] = [:]
    private(set) var coachErrors: [Int64: String] = [:]
    /// Coach cards a decision settled, hidden before the reread drops them.
    /// (A merge card waits for the reread: Go decides whether it goes.)
    private(set) var hiddenCoach: Set<Int64> = []
    /// What interrupted actions left, by action id ("" = nothing to read):
    /// asked once per action.
    private(set) var interruptedLines: [Int64: String] = [:]
    /// Days the owner opened or folded; any other day is open only when it is today.
    private var toggled: [Date: Bool] = [:]
    /// Session groups the owner opened or folded; any other one is open
    /// while it holds an item the owner can still judge.
    private var groupToggled: [String: Bool] = [:]
    /// Bumped when the clock passes a point the feed changes at (a take-back's
    /// `undo_until`, midnight): computed rows read `now()` again.
    private(set) var clockTick = 0

    @ObservationIgnored private let deps: Deps
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private let calendar: Calendar
    @ObservationIgnored private let sleep: @Sendable (Duration) async -> Void
    @ObservationIgnored private var wake: Task<Void, Never>?
    @ObservationIgnored private var readToken = 0
    /// The change stamp the last read saw; a tick with the same stamp reads nothing.
    @ObservationIgnored private var stamp: String?
    /// The window the last landed read covered.
    @ObservationIgnored private var readSince: Date?
    @ObservationIgnored private let dayTitle: DateFormatter
    @ObservationIgnored private let clockFormat: DateFormatter

    init(
        workbenchID: Int64,
        journal: WatchmanJournalViewModel,
        actions: AgentActionFeed,
        deps: Deps,
        now: @escaping () -> Date = Date.init,
        calendar: Calendar = .current,
        sleep: @escaping @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    ) {
        self.workbenchID = workbenchID
        self.journal = journal
        self.actions = actions
        self.deps = deps
        self.now = now
        self.calendar = calendar
        self.sleep = sleep
        dayTitle = DateFormatter()
        dayTitle.calendar = calendar
        dayTitle.timeZone = calendar.timeZone
        dayTitle.setLocalizedDateFormatFromTemplate("EEE d MMM")
        clockFormat = DateFormatter()
        clockFormat.calendar = calendar
        clockFormat.timeZone = calendar.timeZone
        clockFormat.locale = Locale(identifier: "en_US_POSIX")
        clockFormat.dateFormat = "HH:mm"
        journal.scope = workbenchID
    }

    func stop() {
        wake?.cancel()
        wake = nil
    }

    // MARK: - Reads

    /// The console's 3 s tick: the feed is read again only when the
    /// database changed since the last read (one `PRAGMA` otherwise); the
    /// turn state is followed either way (the turn lock is a file, not a row).
    func tick() async {
        let current = await deps.changeStamp()
        // No commit, the last read landed and the window did not cross midnight.
        if let current, current == stamp, loadError == nil, readSince == windowStart() {
            followTurn()
            return
        }
        await reload(stamp: current)
    }

    /// Rereads the feed, the Now row, the setup card's rule, the journal
    /// (OK / Correct… read it) and the turn state.
    func reload() async {
        await reload(stamp: await deps.changeStamp())
    }

    /// The feed's window: today and the `windowDays` before it.
    private func windowStart() -> Date {
        calendar.date(byAdding: .day, value: -Self.windowDays, to: calendar.startOfDay(for: now())) ?? now()
    }

    private func reload(stamp current: String?) async {
        readToken += 1
        let token = readToken
        let since = windowStart()
        do {
            let read = try await deps.read(since)
            let mergeSet = await deps.mergeIsSet()
            await journal.load()
            guard token == readToken else { return }
            stamp = current
            readSince = since
            snapshot = read
            mergeMissing = !mergeSet
            loadError = nil
            let merges = Set(read.entries.compactMap { $0.merge?.itemID })
            mergeErrors = mergeErrors.filter { merges.contains($0.key) }
            itemErrors = itemErrors.filter { itemErrorBasis[$0.key] == itemBasis($0.key) }
            itemErrorBasis = itemErrorBasis.filter { itemErrors[$0.key] != nil }
            hiddenCoach.formIntersection(Set(read.entries.compactMap { $0.coach?.proposalID }))
        } catch is CancellationError {
            return
        } catch {
            guard token == readToken else { return }
            loadError = "Could not read the feed: \(error.localizedDescription)"
        }
        followTurn()
        scheduleWake()
        await readInterrupted(since: since, token: token)
    }

    /// Go alone reads what an interrupted call left (`AfterInterrupted`).
    /// Asked again on every reread (each follows a commit), so a later state
    /// or a recovered tower replaces the line; a failed ask keeps the lines
    /// already read and gives the rest Go's words for an unreadable state.
    private func readInterrupted(since: Date, token: Int) async {
        let asked = snapshot.entries.compactMap(\.action)
            .filter { $0.error == OrchestratorFeedQueries.interruptedReason && $0.interrupted == nil }
            .map(\.actionID)
        guard !asked.isEmpty else { return }
        do {
            let lines = try await deps.interrupted(since)
            guard token == readToken else { return }
            for id in asked { interruptedLines[id] = lines[id] ?? "" }
        } catch is CancellationError {
            return
        } catch {
            guard token == readToken else { return }
            for id in asked where interruptedLines[id] == nil { interruptedLines[id] = Self.interruptedUnreadable }
        }
    }

    /// The composer is off while a turn of this chat runs, the phone's too.
    /// A probe that fails keeps the composer as it was and decides nothing about partial replies (decision #81);
    /// the console's tick probes again every few seconds (`tick`), so the next read that succeeds settles it.
    func followTurn() {
        let probe = deps.turnRuns(snapshot.conversationID)
        turnUnknown = probe == .unknown
        if !turnUnknown { composerDisabled = probe == .running }
        recordSettledPartials()
    }

    /// Asked right after the turn state: a reload's snapshot is recorded by
    /// the followTurn at its end, never against a stale composer state.
    private func recordSettledPartials() {
        guard !composerDisabled, !turnUnknown else { return }
        for message in snapshot.entries.compactMap(\.message) where message.status == "partial" {
            settledPartials.insert(message.messageID)
        }
    }

    /// The clock passed a take-back's undo window or midnight.
    func clockDidChange() {
        clockTick += 1
        scheduleWake()
    }

    private func scheduleWake() {
        wake?.cancel()
        let current = now()
        var next = calendar.date(byAdding: .day, value: 1, to: calendar.startOfDay(for: current)) ?? current
        for entry in snapshot.entries {
            if let until = entry.action.flatMap({ Self.result($0.resultJSON).undoUntil }), until > current, until < next {
                next = until
            }
        }
        let wait = Duration.milliseconds(Int64((next.timeIntervalSince(current) * 1000).rounded(.up)))
        let sleep = sleep
        wake = Task { [weak self] in
            await sleep(wait)
            guard !Task.isCancelled else { return }
            self?.clockDidChange()
        }
    }

    // MARK: - Days

    var days: [OrchestratorFeedDay] {
        _ = clockTick
        let today = calendar.startOfDay(for: now())
        var byDay: [Date: [OrchestratorFeedEntry]] = [:]
        for entry in snapshot.entries where isShown(entry) {
            byDay[calendar.startOfDay(for: entry.at), default: []].append(entry)
        }
        return byDay.keys.sorted().map { day in
            let all = byDay[day] ?? []
            // A held call stays in the day, cleared or not: Confirm is still owed.
            let cleared = all.filter(Self.foldsAsCleared)
            let entries = all.filter { !Self.foldsAsCleared($0) }
            let expanded = toggled[day] ?? (day == today)
            return OrchestratorFeedDay(
                id: day, title: title(day, today: today), summary: Self.summary(all), entries: entries,
                cleared: cleared, isExpanded: expanded,
                pinned: expanded ? [] : entries.filter { $0.action?.status == "pending" })
        }
    }

    func toggleDay(_ day: Date) {
        let today = calendar.startOfDay(for: now())
        toggled[day] = !(toggled[day] ?? (day == today))
    }

    private static func foldsAsCleared(_ entry: OrchestratorFeedEntry) -> Bool {
        guard let action = entry.action else { return false }
        return action.cleared && action.status != "pending"
    }

    private func isShown(_ entry: OrchestratorFeedEntry) -> Bool {
        if let coach = entry.coach { return !hiddenCoach.contains(coach.proposalID) }
        return true
    }

    private func title(_ day: Date, today: Date) -> String {
        if day == today { return "Today" }
        if calendar.date(byAdding: .day, value: 1, to: day) == today { return "Yesterday" }
        return dayTitle.string(from: day)
    }

    static func summary(_ entries: [OrchestratorFeedEntry]) -> String {
        let messages = entries.filter { $0.kind == .message }.count
        let events = entries.reduce(0) { sum, entry in
            switch entry.kind {
            case .message: sum
            case .watchman: sum + (entry.watchman?.items.count ?? 0)
            default: sum + 1
            }
        }
        return "\(events) \(events == 1 ? "event" : "events"), \(messages) \(messages == 1 ? "message" : "messages")"
    }

    // MARK: - Now

    /// Always there: a project with no Now yet still gets the header and
    /// Refresh, and a failed first build its banner.
    var nowCard: OrchestratorNowCard {
        let row = snapshot.now
        let time = row?.builtAt.map(clock) ?? ""
        let meta = [time, row?.trigger ?? ""].filter { !$0.isEmpty }.joined(separator: ", ")
        let header = meta.isEmpty ? "Now" : "Now · \(meta)"
        let error = refreshError ?? row?.error
        let banner: String?
        if let error {
            // A Now never built has no time to name: the spec's line without its first clause.
            banner = time.isEmpty
                ? "Could not refresh (\(error)). The feed below is live."
                : "Summary from \(time) — could not refresh (\(error)). The feed below is live."
        } else if deps.backgroundPaused() {
            banner = Self.pausedLine
        } else if let built = row?.builtAt, let newest = row?.newestEvent, newest >= built {
            // Stale by age (§4.2): an event that rebuilds Now (§6.4) came
            // after the paragraph — a chat's move_target included, never a
            // chat turn or a coach card as such.
            banner = Self.staleLine(time)
        } else {
            banner = nil
        }
        return OrchestratorNowCard(body: row?.body ?? "", header: header, banner: banner, bannerIsError: error != nil)
    }

    func refreshNow() async {
        guard !refreshing else { return }
        refreshing = true
        defer { refreshing = false }
        do {
            try await deps.refresh()
            refreshError = nil
        } catch {
            refreshError = Self.sentence(error)
        }
        await reload()
    }

    // MARK: - Actions

    func line(_ action: OrchestratorActionEntry) -> OrchestratorActionLine {
        _ = clockTick
        let result = Self.result(action.resultJSON)
        let mark: OrchestratorActionLine.Mark
        var text = result.line.isEmpty ? Self.verb(action.tool) : result.line
        var detail: String?
        switch action.status {
        case "pending": mark = .confirm
        case "approved", "executing": mark = .queued
        case "failed":
            if action.error == OrchestratorFeedQueries.interruptedReason {
                mark = .failed
                text = Self.interruptedText
                detail = (action.interrupted ?? interruptedLines[action.actionID]).flatMap { $0.isEmpty ? nil : $0 }
            } else if result.refused != nil {
                mark = .refused
                text = result.line.isEmpty ? action.error : result.line
            } else {
                mark = .failed
                detail = action.error.isEmpty ? nil : action.error
            }
        case "rejected": mark = .refused
        default: mark = text.hasPrefix("Queued") ? .queued : .done
        }
        var undo = OrchestratorActionLine.Undo.none
        if undoing.contains(action.actionID) {
            undo = .undoing
        } else if let stored = action.undo {
            if !stored.undoneAt.isEmpty {
                undo = .undone
            } else if action.status == "applied", result.undoUntil.map({ $0 > now() }) ?? true {
                undo = .available
            }
        }
        let session = result.sessionID ?? Self.argSession(action.argsJSON)
        return OrchestratorActionLine(mark: mark, text: text, detail: detail, diff: result.diff, session: session,
                                      undo: undo, undoNote: undoNotes[action.actionID], opens: result.open)
    }

    /// The undo link: applied at once through `orchestrator.undo`, no card.
    func undo(_ actionID: Int64) async {
        guard !undoing.contains(actionID) else { return }
        undoing.insert(actionID)
        do {
            undoNotes[actionID] = try await deps.undo(actionID).text
        } catch {
            undoNotes[actionID] = Self.sentence(error)
        }
        undoing.remove(actionID)
        await reload()
    }

    /// Confirm on a held call: the chat's action feed, pinned to the args the card shows.
    func confirm(_ action: OrchestratorActionEntry) async {
        await actions.approve(action.actionID, shownArgs: action.argsJSON)
        await reload()
    }

    func cancel(_ action: OrchestratorActionEntry) async {
        await actions.reject(action.actionID)
        await reload()
    }

    func actionError(_ actionID: Int64) -> String? {
        actions.rowErrors[actionID]?.message
    }

    /// A refusal's link: the setup card above the feed, or Project setup's Watchman section.
    func openRefusal(_ action: OrchestratorActionEntry) {
        switch Self.result(action.resultJSON).open {
        case "setup_card":
            mergeMissing = true
            setupCardFocus += 1
        case "project_setup":
            deps.openProjectSetup()
        default:
            break
        }
    }

    /// Open #N: the session on screen, never resumed. Only a session the
    /// fresh read did not find is called gone; a failed read says nothing here.
    func openSession(_ sessionID: Int64) async {
        notice = await deps.openSession(sessionID) == .gone ? Self.sessionGone : nil
    }

    // MARK: - Cards

    func mergeText(_ merge: OrchestratorMergeEntry) -> OrchestratorMergeCardText {
        OrchestratorMergeCardText(merge)
    }

    /// I merged it / Check again (`anyway` false) and Settle anyway (true).
    /// The reread decides whether the card goes; a refusal stays on the card
    /// while it does.
    func merged(_ merge: OrchestratorMergeEntry, anyway: Bool) async {
        mergeErrors[merge.itemID] = nil
        do {
            try await deps.merged(merge.itemID, anyway)
        } catch {
            mergeErrors[merge.itemID] = Self.sentence(error)
        }
        await reload()
    }

    func decideCoach(_ coach: OrchestratorCoachEntry, accept: Bool) async {
        coachErrors[coach.proposalID] = nil
        if let reason = await deps.coach(coach.proposalID, accept) {
            coachErrors[coach.proposalID] = reason
            return
        }
        hiddenCoach.insert(coach.proposalID)
        await reload()
    }

    // MARK: - Twin items

    /// OK: WATCHMAN-03's feedback write, through the journal.
    func ok(_ itemID: Int64) async {
        itemErrors[itemID] = nil
        let error = await journal.ok(itemID)
        await journal.load()
        setItemError(itemID, error)
    }

    private func setItemError(_ itemID: Int64, _ error: String?) {
        itemErrors[itemID] = error
        itemErrorBasis[itemID] = error == nil ? nil : itemBasis(itemID)
    }

    private func itemBasis(_ itemID: Int64) -> ItemBasis {
        let items = snapshot.entries.compactMap(\.watchman).flatMap(\.items)
        let item = items.first { $0.source == "item" && $0.id == itemID }
        return ItemBasis(item: item, state: journal.feedState(itemID))
    }

    /// Correct…: the journal's sheet; the journal reads first when it does not hold the item yet.
    func correct(_ itemID: Int64) async {
        if journal.feedState(itemID) == nil { await journal.load() }
        journal.beginCorrect(itemID)
    }

    /// Retry on a correction stored but not delivered.
    func retrySend(_ itemID: Int64) async {
        await journal.retrySend(itemID)
    }

    /// Undo on a relevance close (the journal's Undo).
    func undoItem(_ itemID: Int64) async {
        itemErrors[itemID] = nil
        setItemError(itemID, await journal.undo(itemID))
    }

    /// Mark done on a check nobody ran (the Inbox lists only Waiting for you since the journal moved here).
    func markDone(_ itemID: Int64) async {
        itemErrors[itemID] = nil
        let failure = await journal.markDone(itemID)
        await journal.load()
        setItemError(itemID, failure)
    }

    /// The item's last OK / Undo failure (or Undo's "nothing reopened").
    func itemError(_ itemID: Int64) -> String? {
        itemErrors[itemID]
    }

    // MARK: - Session groups

    func group(_ entry: OrchestratorFeedEntry) -> OrchestratorSessionGroup? {
        guard let group = entry.watchman else { return nil }
        let items = group.items.map { item in
            OrchestratorSessionGroup.Item(
                id: "\(item.source)-\(item.id)", item: item, parkedLine: Self.parkedLine(item),
                state: item.source == "item" ? journal.feedState(item.id) : nil)
        }
        // A twin item it settled, or a decision it logged (session_decisions
        // rows carry no state: logging one is the decision).
        let decided = group.items.filter {
            $0.source == "decision"
                || WatchmanTwinDecision.isDecision(state: $0.state, kind: $0.kind, outcome: $0.outcome)
        }.count
        // Every item is journalled unsure (D43), a park included: count it among the twin's decisions only.
        let unsure = items.filter {
            $0.state?.unsure == true
                && WatchmanTwinDecision.isDecision(state: $0.item.state, kind: $0.item.kind, outcome: $0.item.outcome)
        }.count
        var parts: [String] = []
        if decided > 0 { parts.append("Watchman decided \(decided)") }
        if unsure > 0 { parts.append("\(unsure) unsure") }
        parts += items.compactMap(\.parkedLine)
        let times = group.items.compactMap { FeedStamp.parse($0.at)?.date }.sorted()
        var span = ""
        if let first = times.first, let last = times.last {
            span = clock(first) == clock(last) ? clock(first) : "\(clock(first))–\(clock(last))"
        }
        // A group with no session is a target's: say so, or its number reads as a session's.
        let number = group.sessionID > 0 ? "#\(group.sessionID)" : group.targetID > 0 ? "target #\(group.targetID)" : ""
        let title = number.isEmpty ? group.sessionTitle : "\(number) \(group.sessionTitle)".trimmingCharacters(in: .whitespaces)
        let judgeable = items.contains { $0.state?.canJudge == true }
        return OrchestratorSessionGroup(
            id: entry.id, sessionID: group.sessionID, title: title, summary: parts.joined(separator: " · "),
            span: span, parked: items.contains { $0.parkedLine != nil },
            isExpanded: groupToggled[entry.id] ?? judgeable, items: items)
    }

    func toggleGroup(_ entry: OrchestratorFeedEntry) {
        guard let group = group(entry) else { return }
        groupToggled[entry.id] = !group.isExpanded
    }

    /// A parked item (`outcome = 'parked'`, whatever its state): "parked — <why>".
    static func parkedLine(_ item: OrchestratorWatchmanItem) -> String? {
        guard item.outcome == "parked" else { return nil }
        return item.parkReason.isEmpty ? "parked" : "parked — \(item.parkReason)"
    }

    // MARK: - Chat

    func clearChat() async {
        do {
            try await deps.clear()
            notice = nil
        } catch {
            notice = Self.sentence(error)
        }
        await reload()
    }

    // MARK: - Helpers

    struct ActionResult: Equatable {
        var line = ""
        var diff: String?
        var sessionID: Int64?
        var undoUntil: Date?
        var refused: String?
        var open: String?
    }

    static func result(_ json: String) -> ActionResult {
        guard let data = json.data(using: .utf8),
              let object = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any] else { return ActionResult() }
        var result = ActionResult()
        result.line = object["line"] as? String ?? ""
        result.diff = (object["diff"] as? String).flatMap { $0.isEmpty ? nil : $0 }
        result.sessionID = (object["session_id"] as? NSNumber)?.int64Value
        result.undoUntil = (object["undo_until"] as? String).flatMap { FeedStamp.parse($0)?.date }
        result.refused = object["refused"] as? String
        result.open = object["open"] as? String
        return result
    }

    private static func argSession(_ json: String) -> Int64? {
        guard let data = json.data(using: .utf8),
              let object = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any] else { return nil }
        return (object["session_id"] as? NSNumber)?.int64Value
    }

    static let answerFailed = "The Watchman could not answer. Check what this turn did before you send it again."
    static let answerCut = "The answer was cut off."

    /// The note this feed draws under a message: the reply of the turn still running is `partial` while it
    /// streams, so it is no "cut off" until that turn ends. A partial reply already seen with no turn
    /// running was cut off, and keeps its note while the next send's turn starts. While the turn state is
    /// unknown the newest one may still stream, so it is no "cut off" either.
    func note(_ message: OrchestratorMessageEntry) -> String? {
        if message.status == "partial", composerDisabled || turnUnknown, !settledPartials.contains(message.messageID) {
            let newest = snapshot.entries.compactMap(\.message).filter { $0.role == "assistant" }.map(\.messageID).max()
            if newest == message.messageID { return nil }
        }
        return Self.messageNote(message)
    }

    /// The line under a reply that failed or stopped part-way; nil for the owner's words and a whole reply.
    static func messageNote(_ message: OrchestratorMessageEntry) -> String? {
        guard message.role != "user" else { return nil }
        switch message.status {
        case "error": return answerFailed
        case "partial": return answerCut
        default: return nil
        }
    }

    /// A held call's arguments as "key: value" lines, for the Confirm card.
    static func argsLines(_ json: String) -> [String] {
        guard let data = json.data(using: .utf8),
              let object = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any] else {
            return json.isEmpty ? [] : [json]
        }
        return object.keys.sorted().map { key in
            let value = object[key]
            // An undo's setting change (the tower fills it in): "key: from → value", "" being the default.
            if key == "setting", let change = value as? [String: Any], let name = change["key"] as? String {
                func side(_ text: Any?) -> String { (text as? String).flatMap { $0.isEmpty ? nil : $0 } ?? "default" }
                return "\(name.replacingOccurrences(of: "_", with: " ")): \(side(change["from"])) → \(side(change["value"]))"
            }
            let text: String
            if let string = value as? String {
                text = string
            } else if let value, let data = try? JSONSerialization.data(withJSONObject: value, options: [.fragmentsAllowed]),
                      let json = String(data: data, encoding: .utf8) {
                text = json
            } else {
                text = "\(value ?? "")"
            }
            return "\(key.replacingOccurrences(of: "_", with: " ")): \(text)"
        }
    }

    /// A tool's name as a verb phrase, for a row with no result line yet.
    static func verb(_ tool: String) -> String {
        let words = tool.replacingOccurrences(of: "_", with: " ")
        return words.prefix(1).uppercased() + words.dropFirst()
    }

    static func sentence(_ error: Error) -> String {
        (error as? TowerWriteError)?.sentence ?? error.localizedDescription
    }

    private func clock(_ date: Date) -> String {
        clockFormat.string(from: date)
    }
}
