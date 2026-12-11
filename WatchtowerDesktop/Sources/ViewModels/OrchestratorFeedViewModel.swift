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
    /// The undo's own answer this run ("Undone", "changed after — not undone").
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

    /// No action line offers Try again (D19: an interrupted call shows the
    /// state now; the owner asks again in the chat).
    var offersTryAgain: Bool { false }
}

/// The Now card (spec §4.2, §6.4).
struct OrchestratorNowCard: Equatable {
    let body: String
    /// "14:02, after #58 finished".
    let meta: String
    /// Stale or failed: "Summary from 14:02 — could not refresh (…). The feed below is live."
    let banner: String?
    /// Background AI is paused: "paused — Refresh to update".
    let paused: Bool
}

/// The project console's feed, Now card, cards and composer state (spec
/// 2026-12-09 §4.2, plan task 12). Reads `OrchestratorFeedQueries`; every
/// gesture goes through an injected closure, so tests drive it without the
/// tower. OK / Correct… stay `WatchmanJournalViewModel`'s (WATCHMAN-03's
/// feedback write), scoped to this workbench; Confirm stays the chat's
/// `AgentActionFeed` (the shown args' digest), never `orchestrator.confirm`.
@MainActor @Observable
final class OrchestratorFeedViewModel {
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
        /// Whether the project has its own `auto_merge` (the setup card goes then).
        var mergeIsSet: @MainActor () async -> Bool
        /// Coach Accept (true) / Decline (false); nil = done, else the reason.
        var coach: @MainActor (_ proposalID: Int64, _ accept: Bool) async -> String?
        /// Shows the Session view on that session; false = it is gone.
        var openSession: @MainActor (_ sessionID: Int64) -> Bool
        var openProjectSetup: @MainActor () -> Void
        /// A turn of this chat runs: this Mac's own or another process's
        /// (the phone's, through the turn lock).
        var turnRuns: @MainActor (_ conversationID: Int64?) -> Bool
        /// Background AI is paused.
        var backgroundPaused: @MainActor () -> Bool

        static var none: Self {
            Self(read: { _ in .empty }, undo: { _ in OrchestratorUndoResult(applied: false, text: "") },
                 clear: {}, refresh: {}, merged: { _, _ in }, mergeIsSet: { true }, coach: { _, _ in nil },
                 openSession: { _ in false }, openProjectSetup: {}, turnRuns: { _ in false },
                 backgroundPaused: { false })
        }
    }

    static let composerPlaceholder = "Ask about the project, nudge a session, change the setup…"
    static let clearedTitle = "Earlier actions (chat cleared)"
    static let undoingText = "Undoing…"
    /// How far back the feed reads.
    static let windowDays = 7

    let workbenchID: Int64
    let journal: WatchmanJournalViewModel
    let actions: AgentActionFeed

    private(set) var snapshot = Snapshot.empty
    private(set) var showsSetupCard = false
    /// Bumped by a refusal that opens the setup card: the view scrolls to it.
    private(set) var setupCardFocus = 0
    private(set) var composerDisabled = false
    private(set) var loadError: String?
    /// Refresh's own failure, shown as the Now banner.
    private(set) var refreshError: String?
    private(set) var refreshing = false
    /// A line about the last gesture that went nowhere ("Session #62 was deleted.").
    private(set) var notice: String?
    private(set) var undoing: Set<Int64> = []
    private(set) var undoNotes: [Int64: String] = [:]
    private(set) var mergeErrors: [Int64: String] = [:]
    private(set) var coachErrors: [Int64: String] = [:]
    /// Cards a gesture settled, hidden before the reread drops them.
    private(set) var hiddenMerges: Set<Int64> = []
    private(set) var hiddenCoach: Set<Int64> = []
    /// Days the owner opened or folded; any other day is open only when it is today.
    private var toggled: [Date: Bool] = [:]
    /// Bumped when the clock passes a point the feed changes at (a take-back's
    /// `undo_until`, midnight): computed rows read `now()` again.
    private(set) var clockTick = 0

    @ObservationIgnored private let deps: Deps
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private let calendar: Calendar
    @ObservationIgnored private let sleep: @Sendable (Duration) async -> Void
    @ObservationIgnored private var wake: Task<Void, Never>?
    @ObservationIgnored private var readToken = 0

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
        journal.scope = workbenchID
    }

    func stop() {
        wake?.cancel()
        wake = nil
    }

    // MARK: - Reads

    /// Rereads the feed, the Now row, the setup card's rule and the turn state.
    func reload() async {
        readToken += 1
        let token = readToken
        let since = calendar.date(byAdding: .day, value: -Self.windowDays, to: calendar.startOfDay(for: now())) ?? now()
        do {
            let read = try await deps.read(since)
            let mergeSet = await deps.mergeIsSet()
            guard token == readToken else { return }
            snapshot = read
            showsSetupCard = !mergeSet
            loadError = nil
            hiddenMerges.formIntersection(Set(read.entries.compactMap { $0.merge?.itemID }))
            hiddenCoach.formIntersection(Set(read.entries.compactMap { $0.coach?.proposalID }))
        } catch is CancellationError {
            return
        } catch {
            guard token == readToken else { return }
            loadError = "Could not read the feed: \(error.localizedDescription)"
        }
        followTurn()
        scheduleWake()
    }

    /// The composer is off while a turn of this chat runs, the phone's too.
    func followTurn() {
        composerDisabled = deps.turnRuns(snapshot.conversationID)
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
            let cleared = all.filter { $0.action?.cleared == true }
            let entries = all.filter { $0.action?.cleared != true }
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

    private func isShown(_ entry: OrchestratorFeedEntry) -> Bool {
        if let merge = entry.merge { return !hiddenMerges.contains(merge.itemID) }
        if let coach = entry.coach { return !hiddenCoach.contains(coach.proposalID) }
        return true
    }

    private func title(_ day: Date, today: Date) -> String {
        if day == today { return "Today" }
        if calendar.date(byAdding: .day, value: 1, to: day) == today { return "Yesterday" }
        let format = DateFormatter()
        format.calendar = calendar
        format.timeZone = calendar.timeZone
        format.setLocalizedDateFormatFromTemplate("EEE d MMM")
        return format.string(from: day)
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

    var nowCard: OrchestratorNowCard? {
        guard let row = snapshot.now, !row.body.isEmpty else { return nil }
        let time = row.builtAt.map(clock) ?? ""
        let meta = [time, row.trigger].filter { !$0.isEmpty }.joined(separator: ", ")
        let error = refreshError ?? row.error
        let banner = error.map { "Summary from \(time) — could not refresh (\($0)). The feed below is live." }
        return OrchestratorNowCard(body: row.body, meta: meta, banner: banner, paused: deps.backgroundPaused())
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
                text = "Interrupted — result unknown…"
                detail = action.interrupted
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
            showsSetupCard = true
            setupCardFocus += 1
        case "project_setup":
            deps.openProjectSetup()
        default:
            break
        }
    }

    func openSession(_ sessionID: Int64) {
        notice = deps.openSession(sessionID) ? nil : "Session #\(sessionID) was deleted."
    }

    // MARK: - Cards

    func mergeText(_ merge: OrchestratorMergeEntry) -> OrchestratorMergeCardText {
        OrchestratorMergeCardText(merge)
    }

    /// I merged it / Check again (`anyway` false) and Settle anyway (true).
    /// A card whose item changed under it (`.changed`) goes.
    func merged(_ merge: OrchestratorMergeEntry, anyway: Bool) async {
        mergeErrors[merge.itemID] = nil
        do {
            try await deps.merged(merge.itemID, anyway)
        } catch let error as TowerWriteError where error.code == .changed || error.code == .notFound {
            hiddenMerges.insert(merge.itemID)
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
        await journal.ok(itemID)
        await journal.load()
    }

    /// Correct…: the journal's sheet; the journal reads first when it does not hold the item yet.
    func correct(_ itemID: Int64) async {
        if journal.judgement(itemID) == nil { await journal.load() }
        journal.beginCorrect(itemID)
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

    /// A tool's name as a verb phrase, for a row with no result line yet.
    static func verb(_ tool: String) -> String {
        let words = tool.replacingOccurrences(of: "_", with: " ")
        return words.prefix(1).uppercased() + words.dropFirst()
    }

    static func sentence(_ error: Error) -> String {
        (error as? TowerWriteError)?.sentence ?? error.localizedDescription
    }

    private func clock(_ date: Date) -> String {
        let format = DateFormatter()
        format.calendar = calendar
        format.timeZone = calendar.timeZone
        format.locale = Locale(identifier: "en_US_POSIX")
        format.dateFormat = "HH:mm"
        return format.string(from: date)
    }
}
