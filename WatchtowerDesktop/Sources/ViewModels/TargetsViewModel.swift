import Foundation
import GRDB
import WatchtowerCore
import WatchtowerInterface

@MainActor
@Observable
final class TargetsViewModel {
    var todayTargets: [Target] = []
    var allTargets: [Target] = []
    var activeCount: Int = 0
    var overdueCount: Int = 0
    var isLoading = false
    var errorMessage: String?

    // Filters
    var levelFilter: String?
    var statusFilter: String?
    var priorityFilter: String?
    var ownershipFilter: String?
    var tagFilter: String?
    var showDone: Bool = false
    var searchText: String = ""

    /// Distinct tags across all targets, refreshed on every load — feeds the
    /// Label filter menu.
    var availableTags: [String] = []

    private let dbManager: DatabaseManager
    private(set) var observationTask: Task<Void, Never>?
    /// The observation delivered its baseline: a write from now on reaches
    /// the VM (tests wait on it); false again after `stopObserving()`.
    private(set) var observationLive = false
    /// Optional injected runner for tests; production uses ProcessCLIRunner.makeDefault().
    private let cliRunner: CLIRunnerProtocol?

    /// The status presses through the tower and each target row's state.
    let presses: TowerPresses

    init(
        dbManager: DatabaseManager,
        cliRunner: CLIRunnerProtocol? = nil,
        tower: (any TowerSending)? = nil
    ) {
        self.dbManager = dbManager
        self.cliRunner = cliRunner
        presses = TowerPresses(tower: tower)
        presses.reread = { [weak self] in self?.load() }
    }

    func startObserving() {
        guard observationTask == nil else { return }
        load()
        let dbPool = dbManager.dbPool
        observationTask = Task { [weak self] in
            // Track (row count, latest update), not just the count: same-row
            // updates — e.g. a brief run's ad-hoc VM applying
            // update_title/priority/due — must refresh this shared VM too,
            // not only inserts/deletes.
            let observation = ValueObservation.tracking { db -> String in
                let count = try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM targets") ?? 0
                let latest = try String.fetchOne(db, sql: "SELECT MAX(updated_at) FROM targets") ?? ""
                return "\(count)|\(latest)"
            }
            do {
                var baseline = true
                for try await _ in observation.values(in: dbPool) {
                    // The first value is the baseline (`load()` read it); from
                    // here on every change reaches the VM.
                    if baseline {
                        baseline = false
                        if !Task.isCancelled { self?.observationLive = true }
                        continue
                    }
                    // A released VM ends the loop, so its observer leaves the pool
                    // at the next change even if no view called stopObserving().
                    guard !Task.isCancelled, let self else { break }
                    self.load()
                }
            } catch {}
        }
    }

    /// Cancels the GRDB observation; the view calls it from onDisappear.
    func stopObserving() {
        observationTask?.cancel()
        observationTask = nil
        observationLive = false
    }

    func load() {
        isLoading = true
        do {
            let result = try dbManager.dbPool.read { db in
                let counts = try TargetQueries.fetchCounts(db)
                var filter = TargetFilter()
                filter.level = self.levelFilter
                filter.status = self.statusFilter
                filter.priority = self.priorityFilter
                filter.ownership = self.ownershipFilter
                filter.tag = self.tagFilter
                filter.includeDone = self.showDone
                if !self.searchText.isEmpty {
                    filter.search = self.searchText
                }
                let all = try TargetQueries.fetchAll(db, filter: filter)
                let tags = try TargetQueries.fetchDistinctTags(db)
                return (all, counts, tags)
            }

            let targets = result.0
            activeCount = result.1.active
            overdueCount = result.1.overdue
            availableTags = result.2

            // Today: overdue + due today + high priority active
            todayTargets = targets.filter { target in
                target.isActive && (target.isOverdue || target.isDueToday || target.priority == "high")
            }

            // All: everything else
            let todayIDs = Set(todayTargets.map(\.id))
            allTargets = targets.filter { !todayIDs.contains($0.id) }

            errorMessage = nil
        } catch {
            todayTargets = []
            allTargets = []
            errorMessage = error.localizedDescription
        }
        isLoading = false
    }

    /// A write to a target deleted elsewhere (the agent over MCP, the CLI)
    /// reloads first: this VM's `ValueObservation` never sees another
    /// process's delete, so without it the vanished row would stay on screen
    /// and fail the same way on every retry. The message is set after the
    /// reload, which clears `errorMessage` on success.
    private func reportWriteFailure(_ what: String, _ error: Error) {
        // A save queued behind the owner's own delete has nothing left to save. Before
        // `load`, which would clear what the delete said.
        if let gone = error as? TargetNotFoundError, deletedIDs.contains(gone.id) { return }
        if error is TargetNotFoundError || error is TargetSubItemsChangedError || error is TargetNotesChangedError {
            load()
        }
        errorMessage = "Failed to \(what): \(error.localizedDescription)"
    }

    // MARK: - Writes (board #670)
    //
    // Every write awaits the writer in this view model's one chain
    // (`SerialWrites`), so two edits land in the order they were made and a
    // busy database never freezes the UI. The list reloads only once a write
    // landed; a failed one leaves everything as it was and says why in
    // `errorMessage`. Each mutator returns whether it wrote (nil on failure
    // for those that return a value), which the action executor and the
    // composers use. The duplicate-press guard is the view's
    // (`pendingWrites`, keyed per row by `subItemKey`/`noteKey`/`tagKey`): the executor's
    // writes never wait behind it.

    @ObservationIgnored private let writes = SerialWrites()
    /// The views' one-pending-write-per-control guard.
    let pendingWrites = PendingWrites()
    /// A write asked for has not landed or failed yet.
    var isWriting: Bool { writes.depth > 0 }

    /// Targets this view model deleted: a page going away saves nothing to them.
    @ObservationIgnored private(set) var deletedIDs: Set<Int> = []

    /// The `pendingWrites` key of one checklist row's check, edit or
    /// remove: that row takes no second one while it waits.
    static func subItemKey(_ id: Int, _ text: String) -> String { "subItem:\(id):\(text)" }
    /// The key of one note's remove.
    static func noteKey(_ id: Int, _ note: TargetNote) -> String { "note:\(id):\(note.createdAt)|\(note.text)" }
    /// The key of one label's remove.
    static func tagKey(_ id: Int, _ tag: String) -> String { "tag:\(id):\(tag)" }
    /// The key of a target's delete.
    static func deleteKey(_ id: Int) -> String { "delete:\(id)" }

    /// One write in the chain: reloads on success, reports on failure.
    /// - Returns: the body's value, nil when the write failed.
    @discardableResult
    private func perform<T: Sendable>(
        _ what: String,
        _ body: @escaping @Sendable (Database) throws -> T
    ) async -> T? {
        do {
            let pool = dbManager.dbPool
            let value = try await writes.runThrowing { try await pool.write(body) }
            load()
            return value
        } catch {
            reportWriteFailure(what, error)
            return nil
        }
    }

    /// `perform` for a write with no value: whether it landed.
    private func write(_ what: String, _ body: @escaping @Sendable (Database) throws -> Void) async -> Bool {
        await perform(what, body) != nil
    }

    @discardableResult
    func markDone(_ target: Target) async -> Bool {
        await updateStatus(target, to: "done")
    }

    @discardableResult
    func dismiss(_ target: Target) async -> Bool {
        await updateStatus(target, to: "dismissed")
    }

    /// Snooze to the owner's picked day (`targets.snooze`, a bare
    /// `yyyy-MM-dd` date, as the Targets tab's day picker wrote it).
    @discardableResult
    func snooze(_ target: Target, until: Date) async -> Bool {
        let id = Int64(target.id)
        let day = Self.snoozeDay(until)
        return await statusPress(.targetsSnooze, target.id, label: TowerPressText.snoozing, variant: day) {
            TargetSnoozeRequest(requestID: $0, id: id, until: day)
        } != nil
    }

    /// `until`'s owner-local day, the form a snooze from the Targets tab stores.
    nonisolated static func snoozeDay(_ until: Date) -> String {
        let fmt = DateFormatter()
        fmt.dateFormat = "yyyy-MM-dd"
        fmt.locale = Locale(identifier: "en_US_POSIX")
        return fmt.string(from: until)
    }

    /// Checks or unchecks the sub-item at `index` as the owner saw it: it
    /// becomes the opposite of its shown state.
    @discardableResult
    func toggleSubItem(_ target: Target, index: Int) async -> Bool {
        let shown = target.decodedSubItems
        guard index >= 0, index < shown.count else { return false }
        let done = !shown[index].done
        return await mutateSubItems(target, shown: shown[index], at: index) { items, at in items[at].done = done }
    }

    @discardableResult
    func updateText(_ target: Target, to text: String) async -> Bool {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return false }
        let id = target.id
        return await perform("update text") { db in try TargetQueries.updateText(db, id: id, text: trimmed) } != nil
    }

    @discardableResult
    func updateIntent(_ target: Target, to intent: String) async -> Bool {
        let id = target.id
        let trimmed = intent.trimmingCharacters(in: .whitespacesAndNewlines)
        return await perform("update intent") { db in
            try TargetQueries.updateIntent(db, id: id, intent: trimmed)
        } != nil
    }

    /// Writes only over `expected`, the Intent the new one was written from
    /// (a text proposed in a brainstorm). An Intent that is another one by
    /// now stays, and `TargetIntentConflictError` is thrown; any other
    /// failure answers false, as above.
    func updateIntent(_ target: Target, to intent: String, ifUnchangedFrom expected: String) async throws -> Bool {
        let id = target.id
        let trimmed = intent.trimmingCharacters(in: .whitespacesAndNewlines)
        let conflict = await perform("update intent") { db -> TargetIntentConflictError? in
            do {
                try TargetQueries.updateIntent(db, id: id, intent: trimmed, ifUnchangedFrom: expected)
                return nil
            } catch let error as TargetIntentConflictError {
                return error
            }
        }
        guard let conflict else { return false }
        if let conflict { throw conflict }
        return true
    }

    @discardableResult
    func updateDueDate(_ target: Target, to dueDate: String) async -> Bool {
        let id = target.id
        return await perform("update due date") { db in
            try TargetQueries.updateDueDate(db, id: id, dueDate: dueDate)
        } != nil
    }

    @discardableResult
    func updateOwnership(_ target: Target, to ownership: String) async -> Bool {
        let id = target.id
        return await perform("update ownership") { db in
            try TargetQueries.updateOwnership(db, id: id, ownership: ownership)
        } != nil
    }

    @discardableResult
    func updateBlocking(_ target: Target, to blocking: String) async -> Bool {
        let id = target.id
        let trimmed = blocking.trimmingCharacters(in: .whitespacesAndNewlines)
        return await perform("update blocking") { db in
            try TargetQueries.updateBlocking(db, id: id, blocking: trimmed)
        } != nil
    }

    @discardableResult
    func updateBallOn(_ target: Target, to ballOn: String) async -> Bool {
        let id = target.id
        let trimmed = ballOn.trimmingCharacters(in: .whitespacesAndNewlines)
        return await perform("update ball on") { db in
            try TargetQueries.updateBallOn(db, id: id, ballOn: trimmed)
        } != nil
    }

    /// - Returns: whether the sub-item was written, so the composer keeps
    ///   the owner's draft on a failure (`errorMessage` says why).
    @discardableResult
    func addSubItem(_ target: Target, text: String) async -> Bool {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return false }
        return await mutateSubItems(target) { items, _ in items.append(TargetSubItem(text: trimmed, done: false)) }
    }

    @discardableResult
    func removeSubItem(_ target: Target, index: Int) async -> Bool {
        let shown = target.decodedSubItems
        guard index >= 0, index < shown.count else { return false }
        return await mutateSubItems(target, shown: shown[index], at: index) { items, at in items.remove(at: at) }
    }

    @discardableResult
    func editSubItem(_ target: Target, index: Int, newText: String) async -> Bool {
        let trimmed = newText.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return false }
        let shown = target.decodedSubItems
        guard index >= 0, index < shown.count else { return false }
        return await mutateSubItems(target, shown: shown[index], at: index) { items, at in items[at].text = trimmed }
    }

    @discardableResult
    func moveSubItem(_ target: Target, from source: IndexSet, to destination: Int) async -> Bool {
        let shown = target.decodedSubItems
        // `move(fromOffsets:toOffset:)` traps out of range, and a drag can outlive
        // the list it started in (a CLI write, another window, a Remove).
        guard let lowest = source.min(), let highest = source.max(),
              lowest >= 0, highest < shown.count,
              destination >= 0, destination <= shown.count else { return false }
        let texts = shown.map(\.text)
        let id = target.id
        return await write("update sub-items") { db in
            var items = try Self.freshSubItems(db, id: id)
            let fresh = items.map(\.text)
            if fresh == texts {
                items.move(fromOffsets: source, toOffset: destination)
            } else {
                // The list changed since it was shown (an earlier write in the
                // chain, another window): one dragged row moves before the row
                // it was dropped on, both found where they are now; anything
                // that cannot be told apart is refused rather than shuffled.
                guard source.count == 1, let dragged = source.first,
                      let from = Self.currentIndex(of: texts[dragged], shownAt: dragged, shown: texts, in: fresh) else {
                    throw TargetSubItemsChangedError()
                }
                var to = fresh.count
                if destination < texts.count {
                    guard let anchor = Self.currentIndex(of: texts[destination], shownAt: destination, shown: texts,
                                                         in: fresh) else {
                        throw TargetSubItemsChangedError()
                    }
                    to = anchor
                }
                items.move(fromOffsets: IndexSet(integer: from), toOffset: to)
            }
            try TargetQueries.updateSubItems(db, id: id, subItems: items)
        }
    }

    @discardableResult
    func replaceSubItems(_ target: Target, items: [TargetSubItem]) async -> Bool {
        let id = target.id
        return await write("update sub-items") { db in
            try TargetQueries.updateSubItems(db, id: id, subItems: items)
        }
    }

    @discardableResult
    func updateSubItemDueDate(_ target: Target, index: Int, dueDate: String?) async -> Bool {
        let shown = target.decodedSubItems
        guard index >= 0, index < shown.count else { return false }
        return await mutateSubItems(target, shown: shown[index], at: index) { items, at in
            items[at].dueDate = dueDate
        }
    }

    /// A read-modify-write of the checklist: the list is read back inside
    /// the write's transaction, so a change made meanwhile (an earlier write
    /// in the chain, the agent, another window) is kept. An edit of one item
    /// (`shown`, at `index` when the owner acted) applies to that item where
    /// it is now (`change` gets its current index): an earlier write may
    /// have moved it. It is refused when the list changed and the item
    /// cannot be told apart (gone, or its text on several rows), so it never
    /// lands on the wrong one — not even on a duplicate of it.
    private func mutateSubItems(
        _ target: Target,
        shown: TargetSubItem? = nil,
        at index: Int = 0,
        _ change: @escaping @Sendable (inout [TargetSubItem], Int) -> Void
    ) async -> Bool {
        let id = target.id
        let shownText = shown?.text
        let shownTexts = target.decodedSubItems.map(\.text)
        return await write("update sub-items") { db in
            var items = try Self.freshSubItems(db, id: id)
            var at = index
            if let shownText {
                guard let current = Self.currentIndex(of: shownText, shownAt: index, shown: shownTexts,
                                                      in: items.map(\.text)) else {
                    throw TargetSubItemsChangedError()
                }
                at = current
            }
            change(&items, at)
            try TargetQueries.updateSubItems(db, id: id, subItems: items)
        }
    }

    /// Where the entry shown at `index` with `key` is now: its slot while
    /// the list is as shown; after a change, the one slot holding a key that
    /// was unique when shown too; nil otherwise (gone, or a duplicate that
    /// cannot be told apart).
    nonisolated static func currentIndex(of key: String, shownAt index: Int, shown: [String], in keys: [String]) -> Int? {
        if keys == shown { return index < keys.count ? index : nil }
        let matches = keys.indices.filter { keys[$0] == key }
        guard matches.count == 1, shown.filter({ $0 == key }).count == 1 else { return nil }
        return matches[0]
    }

    nonisolated private static func freshSubItems(_ db: Database, id: Int) throws -> [TargetSubItem] {
        guard let fresh = try TargetQueries.fetchByID(db, id: id) else { throw TargetNotFoundError(id: id) }
        return fresh.decodedSubItems
    }

    // MARK: - Notes

    private static let iso8601Formatter: ISO8601DateFormatter = {
        let fmt = ISO8601DateFormatter()
        fmt.formatOptions = [.withInternetDateTime]
        return fmt
    }()

    /// - Returns: whether the note was written, so the composer keeps the
    ///   owner's draft on a failure (`errorMessage` says why).
    @discardableResult
    func addNote(_ target: Target, text: String) async -> Bool {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return false }
        let note = TargetNote(text: trimmed, createdAt: Self.iso8601Formatter.string(from: Date()))
        return await mutateNotes(target) { notes in notes.append(note) }
    }

    @discardableResult
    func removeNote(_ target: Target, index: Int) async -> Bool {
        let shown = target.decodedNotes
        guard index >= 0, index < shown.count else { return false }
        let (text, createdAt) = (shown[index].text, shown[index].createdAt)
        let shownKeys = shown.map { "\($0.createdAt)|\($0.text)" }
        return await mutateNotes(target) { notes in
            // The note where it is now; refused once it cannot be found (see mutateSubItems).
            let keys = notes.map { "\($0.createdAt)|\($0.text)" }
            guard let at = Self.currentIndex(of: "\(createdAt)|\(text)", shownAt: index, shown: shownKeys,
                                             in: keys) else {
                throw TargetNotesChangedError()
            }
            notes.remove(at: at)
        }
    }

    /// The notes are read back inside the write's transaction, like the
    /// checklist (`mutateSubItems`).
    private func mutateNotes(
        _ target: Target,
        _ change: @escaping @Sendable (inout [TargetNote]) throws -> Void
    ) async -> Bool {
        let id = target.id
        return await write("update notes") { db in
            guard let fresh = try TargetQueries.fetchByID(db, id: id) else { throw TargetNotFoundError(id: id) }
            var notes = fresh.decodedNotes
            try change(&notes)
            try TargetQueries.updateNotes(db, id: id, notes: notes)
        }
    }

    @discardableResult
    func updatePriority(_ target: Target, to priority: String) async -> Bool {
        let id = target.id
        return await perform("update priority") { db in
            try TargetQueries.updatePriority(db, id: id, priority: priority)
        } != nil
    }

    /// What a label write did: the set changed, or it already was so (the
    /// idempotent no-op cases). Nil from `addTag`/`removeTag` is a failed
    /// write (`errorMessage` says why; the action executor reports it).
    enum LabelEdit {
        case changed
        case unchanged
    }

    @discardableResult
    func addTag(_ target: Target, tag: String) async -> LabelEdit? {
        let id = target.id
        return await perform("add label") { db in try TargetQueries.addTag(db, id: id, tag: tag) }
            .map { $0 ? .changed : .unchanged }
    }

    @discardableResult
    func removeTag(_ target: Target, tag: String) async -> LabelEdit? {
        let id = target.id
        return await perform("remove label") { db in try TargetQueries.removeTag(db, id: id, tag: tag) }
            .map { $0 ? .changed : .unchanged }
    }

    @discardableResult
    func updateLevel(_ target: Target, to level: String) async -> Bool {
        // Expand the period to the new level's natural window, anchored on the
        // target's existing period_start so its "when" is preserved (nil for
        // custom/unknown levels → period left untouched).
        let window = Target.periodWindow(for: level, anchoredOn: target.periodStart)
        let id = target.id
        return await perform("update level") { db in
            try TargetQueries.updateLevel(
                db,
                id: id,
                level: level,
                periodStart: window?.start,
                periodEnd: window?.end
            )
        } != nil
    }

    /// The owner's status (`targets.set_status`): Go writes it with history
    /// actor `owner` (PROJ-06), rolls the parents up (PROJ-05) and closes the
    /// target's open Inbox items on done (INBOX-02) in one write.
    @discardableResult
    func updateStatus(_ target: Target, to status: String) async -> Bool {
        let id = Int64(target.id)
        return await statusPress(.targetsSetStatus, target.id, label: TowerPressText.updating, variant: status) {
            TargetStatusRequest(requestID: $0, id: id, status: status)
        } != nil
    }

    /// Moves personal target `id` under `parentID`, or to the top level when
    /// nil (`targets.move`, Move to… and Move to Top Level): Go refuses a
    /// workbench target and a cycle and recomputes both parents' progress in
    /// one write. A press on the row, as a status press: a refusal's sentence
    /// lands in `errorMessage`, the list re-reads after an answer.
    @discardableResult
    func move(_ id: Int, under parentID: Int?) async -> Bool {
        let row = Self.row(id)
        let target = Int64(id)
        let parent = parentID.map(Int64.init)
        let result: ActResult? = await presses.send(
            .targetsMove, row: row, label: TowerPressText.moving, variant: parentID.map(String.init) ?? "top"
        ) {
            TargetMoveRequest(requestID: $0, id: target, parentID: parent)
        }
        if result == nil, case .refused(let sentence) = presses.state(row) {
            errorMessage = sentence
        }
        return result != nil
    }

    /// The Move to… sheet's targets: every personal one, closed ones too, in
    /// the list's order. A failed read says so in `errorMessage` and answers
    /// nil, so the sheet does not open over the banner claiming there are no
    /// other targets.
    func moveCandidates() -> [TargetMovePickerModel.Candidate]? {
        do {
            return try dbManager.dbPool.read { try TargetQueries.fetchMoveCandidates($0) }
        } catch {
            errorMessage = error.localizedDescription
            return nil
        }
    }

    /// The row key of target `id`'s status presses.
    static func row(_ id: Int) -> String { "target:\(id)" }

    /// A status press: Go writes it, the row keeps its state (`presses`), a
    /// failure also says why in `errorMessage`. The list re-reads after an
    /// answer (Go's write is another process's), which shows the parents the
    /// rollup moved too. It stays out of the local edits' chain (`writes`):
    /// a press waiting out the daemon (up to the client's 15 s) never holds
    /// a note or a tag edit of another target behind it. Presses on one
    /// target still go in order (`TowerPresses` queues them per row); a
    /// local edit and a status press touch other columns, so their order
    /// does not matter.
    private func statusPress<Params: Encodable & Sendable>(
        _ command: TowerCommand,
        _ id: Int,
        label: String,
        variant: String,
        _ params: @escaping (String) -> Params
    ) async -> TargetStatusResult? {
        let row = Self.row(id)
        let result: TargetStatusResult? = await presses.send(command, row: row, label: label, variant: variant, params: params)
        if result == nil, case .refused(let sentence) = presses.state(row) {
            errorMessage = sentence
        }
        return result
    }

    @discardableResult
    func updateProgress(_ target: Target, to progress: Double) async -> Bool {
        let id = target.id
        return await perform("update progress") { db in
            try TargetQueries.updateProgress(db, id: id, progress: progress)
        } != nil
    }

    /// Create a child target under `parent`, inheriting its planning period and
    /// level. Used by the task AI agent. Returns the new id, or nil on failure.
    @discardableResult
    func createChild(_ parent: Target, text: String, intent: String, priority: String) async -> Int? {
        let (level, start, end, parentID) = (parent.level, parent.periodStart, parent.periodEnd, parent.id)
        return await perform("create child target") { db in
            try TargetQueries.create(
                db,
                text: text,
                intent: intent,
                level: level,
                periodStart: start,
                periodEnd: end,
                parentId: parentID,
                priority: priority,
                sourceType: "chat",
                sourceID: "target:\(parentID)"
            )
        }
    }

    /// Create a typed link (contributes_to/blocks/related/duplicates) from one
    /// existing target to another. Used by the task AI agent.
    @discardableResult
    func createLink(from sourceID: Int, to targetID: Int, relation: String) async -> Bool {
        await perform("link target") { db in
            try TargetQueries.createLink(db, sourceID: sourceID, targetID: targetID, relation: relation)
        } != nil
    }

    /// Deletes through Go's `targets delete` (#3014): Go removes the target's
    /// Watchman chat folders and stored images after its commit, which a
    /// GRDB delete here would leave on disk. A failed image cleanup still
    /// deletes and says so (`files_ok` covers images only); a chat folder
    /// left behind is logged by Go and swept at the chat's next turn. An
    /// unreadable reply after exit 0 is a delete, and so is a failure on a
    /// target another process deleted first (the board's precedent).
    @discardableResult
    func deleteTarget(_ target: Target) async -> Bool {
        let id = Int64(target.id)
        do {
            let runner = try resolveCLIRunner()
            var filesFailure: String?
            do {
                let result = try await writes.runThrowing {
                    let result = try await WorkbenchCLI(runner: runner).deleteTarget(id: id)
                    // Before the next queued write starts.
                    self.deletedIDs.insert(target.id)
                    return result
                }
                if !result.filesOK { filesFailure = result.filesError.isEmpty ? "unknown error" : result.filesError }
            } catch is DecodingError {
                // The command exited 0: the target is gone, its reply unreadable.
            }
            deletedIDs.insert(target.id)
            load()
            if let filesFailure {
                errorMessage = "Deleted the target, but could not remove its stored files: \(filesFailure)"
            }
            return true
        } catch {
            if await targetGone(id) {
                // Deleted elsewhere meanwhile: what the owner asked for.
                deletedIDs.insert(target.id)
                load()
                errorMessage = nil
                return true
            }
            reportWriteFailure("delete", error)
            return false
        }
    }

    /// Whether the target's row is confirmed gone; a failed read is not.
    private func targetGone(_ id: Int64) async -> Bool {
        let exists = try? await dbManager.dbPool.read { db in
            try Bool.fetchOne(db, sql: "SELECT EXISTS(SELECT 1 FROM targets WHERE id = ?)", arguments: [id])
        }
        return exists == false
    }

    func fetchJiraIssue(key: String) -> JiraIssue? {
        guard !key.isEmpty else { return nil }
        return try? dbManager.dbPool.read { db in
            try JiraQueries.fetchIssueByKey(db, key: key)
        }
    }

    /// The target a jump from outside the list opens (a digest's Open, the
    /// Inbox). Nil when it was deleted meanwhile or cannot be read;
    /// `errorMessage` then says which, so the pane is never empty without a
    /// word.
    func targetToOpen(_ id: Int) -> Target? {
        do {
            guard let target = try dbManager.dbPool.read({ db in try TargetQueries.fetchByID(db, id: id) }) else {
                errorMessage = "This target no longer exists"
                return nil
            }
            return target
        } catch {
            errorMessage = "Couldn't open the target: \(error.localizedDescription)"
            return nil
        }
    }

    func itemByID(_ id: Int) -> Target? {
        do {
            return try dbManager.dbPool.read { db in
                try TargetQueries.fetchByID(db, id: id)
            }
        } catch {
            return nil
        }
    }

    /// Throwing variant of `itemByID` for callers that must tell "no such
    /// row" apart from a failed read (the executor's link validation).
    func fetchByID(_ id: Int) throws -> Target? {
        try dbManager.dbPool.read { db in
            try TargetQueries.fetchByID(db, id: id)
        }
    }

    func fetchLinks(for targetID: Int) -> [TargetLink] {
        do {
            return try dbManager.dbPool.read { db in
                try TargetQueries.fetchLinks(db, targetID: targetID, direction: .both)
            }
        } catch {
            return []
        }
    }

    func submitFeedback(targetID: Int, rating: Int) async {
        let pool = dbManager.dbPool
        do {
            try await writes.runThrowing {
                try await pool.write { db in
                    try FeedbackQueries.addFeedback(
                        db,
                        entityType: "target",
                        entityID: "\(targetID)",
                        rating: rating,
                        comment: ""
                    )
                }
            }
        } catch {
            errorMessage = error.localizedDescription
        }
    }

    // MARK: - Promote sub-item to child target

    /// The bundled `watchtower` binary's runner, nil when there is none; a
    /// test swaps it to reach the missing-CLI path on a machine that has one.
    @ObservationIgnored var defaultCLIRunner: () -> CLIRunnerProtocol? = { ProcessCLIRunner.makeDefault() }

    /// Resolves a CLIRunner via the injected `cliRunner` or, in production, by
    /// locating the bundled `watchtower` binary via `ProcessCLIRunner.makeDefault()`.
    private func resolveCLIRunner() throws -> CLIRunnerProtocol {
        if let runner = cliRunner {
            return runner
        }
        if let runner = defaultCLIRunner() {
            return runner
        }
        throw PromoteSubItemError.cliNotFound
    }

    /// Converts the sub-item at `index` of `target` into a standalone child
    /// target with `parent_id = target.id`. Returns the new child's ID.
    ///
    /// On failure: throws to the caller — the caller decides how to surface
    /// the error (sheet typically displays it inline). `errorMessage` is *not*
    /// also set here, to avoid double-channel signaling that would surface the
    /// same error twice (banner + sheet alert).
    @discardableResult
    func promoteSubItem(
        _ target: Target,
        index: Int,
        overrides: PromoteSubItemOverrides = PromoteSubItemOverrides()
    ) async throws -> Int {
        let runner = try resolveCLIRunner()
        let svc = TargetPromoteSubItemService(runner: runner)
        let result = try await svc.promote(
            parentID: target.id,
            index: index,
            overrides: overrides
        )
        // CLI subprocess writes through its own SQLite connection, so GRDB's
        // in-process ValueObservation never sees the change. Refresh manually
        // so the parent's stripped sub_items and the new child show up.
        load()
        return result.id
    }

    /// Batch-promote sub-items of a freshly created parent. Iterates in
    /// descending `index` order so removals from `sub_items` on the Go side
    /// do not invalidate the indices that still need to be promoted.
    func promoteSubItemsAfterCreate(
        parentID: Int,
        items: [(index: Int, overrides: PromoteSubItemOverrides)]
    ) async throws {
        guard !items.isEmpty else { return }
        let runner = try resolveCLIRunner()
        let svc = TargetPromoteSubItemService(runner: runner)
        let sorted = items.sorted { $0.index > $1.index }
        for item in sorted {
            _ = try await svc.promote(
                parentID: parentID,
                index: item.index,
                overrides: item.overrides
            )
        }
        // Same rationale as promoteSubItem: cross-process CLI writes bypass our
        // in-process ValueObservation, so refresh after the batch finishes.
        load()
    }
}

/// A checklist edit whose item moved or changed since the owner saw it, or a
/// reorder of a list that changed: nothing is written and the list reloads.
struct TargetSubItemsChangedError: LocalizedError {
    var errorDescription: String? { "the checklist changed meanwhile — try again" }
}

/// As `TargetSubItemsChangedError`, for a note's removal.
struct TargetNotesChangedError: LocalizedError {
    var errorDescription: String? { "the notes changed meanwhile — try again" }
}

/// Errors emitted by promote-related ViewModel methods.
enum PromoteSubItemError: LocalizedError {
    case cliNotFound

    var errorDescription: String? {
        switch self {
        case .cliNotFound:
            return "watchtower CLI not found"
        }
    }
}
