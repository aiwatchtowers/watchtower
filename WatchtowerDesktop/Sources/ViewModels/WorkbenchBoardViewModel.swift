import Foundation
import GRDB
import WatchtowerCore
import WatchtowerInterface

/// The project page's Board pane: the target tree, one selected target's
/// detail and its comment threads. Owner edits are direct GRDB writes through
/// the same `TargetQueries` mutators the Targets tab uses (the targets
/// dual-path precedent); the status, priority, comment and reply writes go
/// through `WorkbenchOwnerWrites`, which the mobile hub shares. Agent writes arrive from another process
/// (`watchtower mcp --workbench N`), which ValueObservation cannot see, so the
/// pane polls a cheap fingerprint while it is on screen.
@MainActor
@Observable
final class WorkbenchBoardViewModel {
    let projectID: Int64
    private(set) var roots: [WorkbenchBoardNode] = []
    /// The workbench's stored board column definition (board #267), read
    /// with the board. Only the stored one ever reaches the Kanban — an
    /// edit's draft never does (`editColumns`).
    private(set) var boardColumns: WorkbenchBoardColumns = .empty
    /// The column writer (#713 AI-14 §1): `WorkbenchesViewModel.saveBoardColumns`,
    /// Go's `workbench columns --set -`. Set by the view; nil (no CLI) refuses.
    var saveColumns: ((WorkbenchBoardColumns) async throws -> WorkbenchBoardColumns)?
    /// The last column edit's refusal, under Project setup's column rows; the
    /// next edit or its ✕ clears it.
    var columnsError: String?
    /// The column header whose title is an inline field: its Kanban key.
    var renamingColumnKey: String?
    /// Column edits, one after another: each builds on the definition the
    /// previous one stored.
    @ObservationIgnored let columnWrites = SerialWrites()
    var collapsed: Set<Int> = []
    /// The workbench's folders, set by the board view from
    /// `WorkbenchesViewModel.benchFolders`: the cards name their folder, the
    /// panel's Folder menu lists them (spec 2026-11-18 §6.10). nil = unread.
    var folders: BenchFolders?
    var showDone = false
    /// The toolbar's "Archive (K)" (board #301): archived targets back on
    /// the board, dimmed. Session-only like `showDone`.
    var showArchived = false
    /// The board's search field (board #207; `WorkbenchBoardSearch`): view
    /// state, not remembered.
    var searchText = ""
    /// The side panel's navigation stack (spec 2026-10-06 Part 3): target
    /// ids, the open one last. A board click resets it (`select`), the parent
    /// link and a sub-task click push, "‹" pops (`back`).
    private(set) var panelPath: [Int] = []
    var selectedTargetID: Int? { panelPath.last }
    var canGoBack: Bool { panelPath.count > 1 }
    private(set) var selectedComments: [WorkbenchComment] = []
    /// The selected target's images (board target #117), read-only here.
    private(set) var selectedImages: [WorkbenchTargetImage] = []
    /// The selected target's owner asks, newest first (spec 2026-10-03 Part 8).
    private(set) var selectedAsks: [OwnerAskListItem] = []
    /// The selected target's status changes, newest first; read with the
    /// comments on selection and on reload.
    private(set) var selectedHistory: [TargetStatusChange] = []
    /// The target the `selected*` arrays above were read for: a failed
    /// reload after a panel move clears them rather than show the previous
    /// target's under the new header.
    private var loadedTargetID: Int?
    private(set) var errorMessage: String?

    /// Half-typed comments by target id (spec 2026-10-06 Part 3): the
    /// composer edits the open target's entry only, so a draft never follows
    /// the panel to another target, and it survives closing and reopening
    /// its own. Session state, never remembered.
    private var commentDrafts: [Int: String] = [:]

    /// The open target's comment draft; empty with the panel closed, where
    /// a write is ignored.
    var commentDraft: String {
        get { selectedTargetID.flatMap { commentDrafts[$0] } ?? "" }
        set {
            guard let id = selectedTargetID else { return }
            commentDrafts[id] = newValue.isEmpty ? nil : newValue
        }
    }

    /// An open description editor: the text typed so far and the
    /// description it opened with (`saveIntent`'s `original`).
    struct DescriptionDraft: Equatable {
        var text: String
        let original: String
    }

    /// Open description editors by target id (board #417): like comment
    /// drafts, each stays with its own target, so editing another target's
    /// description never replaces a draft kept after a failed save, and
    /// returning to the target reopens its editor. Session state, never
    /// remembered.
    private var descriptionDrafts: [Int: DescriptionDraft] = [:]

    /// List or Kanban, remembered per project.
    var mode: WorkbenchBoardMode {
        didSet { preferences.mode = mode }
    }

    /// The group the board is entered into (spec 2026-10-06 Part 4): any
    /// target with children, at any depth; nil = the whole board. Kanban
    /// and List alike, remembered per project; a stale id shows the whole
    /// board (`WorkbenchBoardScope`). Changed through `enterScope` and
    /// `leaveScope`.
    private(set) var boardScopeID: Int? {
        didSet { preferences.boardScopeID = boardScopeID }
    }

    /// Kanban's "Lanes: By group | None", remembered per project.
    var lanesMode: WorkbenchBoardLanesMode {
        didSet { preferences.lanesMode = lanesMode }
    }

    /// What Kanban lays out: lanes under a totals row, or the flat columns.
    enum KanbanLayout: Equatable {
        case lanes
        case columns
    }

    var kanbanLayout: KanbanLayout { lanesMode == .none ? .columns : .lanes }

    /// Folded lanes as remembered (`Lane.id`, No group = 0), stale ids
    /// included: a target that is a lane again folds again. Read through
    /// `foldedLaneIDs(in:)`.
    private var storedFoldedLanes: Set<Int>

    /// Lanes whose folded Done the owner opened ("✓ N done — show"): this
    /// session only, never remembered (spec 2026-10-06 Part 2).
    private(set) var unfoldedDoneLanes: Set<Int> = []

    var kanban: WorkbenchBoardKanban {
        WorkbenchBoardKanban(
            roots, scopeID: boardScopeID, showDone: showDone, showArchived: showArchived, query: searchText,
            columns: boardColumns
        )
    }

    var rows: [WorkbenchBoardRow] {
        WorkbenchBoardOutline.rows(
            roots, collapsed: collapsed, showDone: showDone, showArchived: showArchived, query: searchText,
            scopeID: boardScopeID
        )
    }

    /// The scope as applied, top-level target first, the scope last: the
    /// path bar. Empty at the board root, a stale scope included.
    var scopePath: [WorkbenchBoardNode] {
        WorkbenchBoardScope.resolve(boardScopeID, in: roots, showArchived: showArchived, query: searchText).path
    }

    /// The scope as applied (nil = the board root): `boardScopeID` unless
    /// it is stale.
    var scopeNode: WorkbenchBoardNode? { scopePath.last }

    /// The K of "Archive (K)": what the toggle adds in the current mode —
    /// every archived target in the list, the archived leaf cards in
    /// Kanban, both under the scope "Archive" on would apply.
    var archivedCount: Int {
        guard mode == .list else { return kanban.archivedCardCount }
        let scope = WorkbenchBoardScope.resolve(boardScopeID, in: roots, showArchived: true).node
        return WorkbenchBoardOutline.archivedCount(scope?.children ?? roots)
    }

    /// What an empty board says when no search is active: the toggle that
    /// would show more, never one that is already on.
    var emptyBoardText: String {
        if !showDone { return "Nothing open. Turn on Show done to see finished work." }
        if !showArchived { return "Everything here is archived. Turn on Archive to see it." }
        return "Nothing to show."
    }

    var selectedNode: WorkbenchBoardNode? {
        selectedTargetID.flatMap { WorkbenchBoardOutline.find($0, in: roots) }
    }

    /// The open target's nearest parent: the panel's parent link. Nil at
    /// the top level.
    var selectedParent: WorkbenchBoardNode? {
        selectedNode?.target.parentId.flatMap { WorkbenchBoardOutline.find($0, in: roots) }
    }

    var threads: [WorkbenchCommentThread] { WorkbenchCommentThread.group(selectedComments) }

    /// The board's banner: the error whenever the panel is not on screen —
    /// the panel shows it in its own row otherwise. Keyed off the node the
    /// panel draws, not the selected id: an id no longer on the board shows
    /// no panel, so the banner must.
    var boardBannerError: String? { selectedNode == nil ? errorMessage : nil }

    /// `WorkbenchesViewModel.onOwnerWrite`, set by the view: every successful owner
    /// write reports its target so the notification center never announces the
    /// owner's own change (e.g. a target the owner marked done).
    var onOwnerWrite: ((Int64, WorkbenchSubject) -> Void)?

    /// Called on every poll tick while the pane is on screen: the view asks
    /// for a drift check (`WorkbenchesViewModel.refreshDrift`, throttled there),
    /// so a git change — a merge, a fetch — that never touches the board
    /// shows too.
    var onPollTick: (() -> Void)?

    /// The owner's new-target writer (board #411): Go's `workbench target
    /// add` (`WorkbenchCLI.addTarget`), the writer the phone's create uses,
    /// so the creation is recorded as the owner's (PROJ-06) and the parent
    /// check and rollup are Go's. Set by the view; nil (no CLI) refuses.
    var addTarget: ((_ title: String, _ intent: String, _ priority: String, _ parentID: Int64?) async throws -> Int64)?

    /// The owner's delete writer: Go's `targets delete`
    /// (`WorkbenchCLI.deleteTarget`), which removes the target's stored image
    /// copies too (PROJ-02). Set by the view; nil (no CLI) refuses.
    var removeTarget: ((_ id: Int64) async throws -> WorkbenchTargetDeleted)?

    /// The target the Delete… confirmation asks about, if any.
    var deleteRequest: Target?
    private(set) var deletingTargetIDs: Set<Int> = []

    /// The open New Task sheet, if any: its parent (nil = the top level).
    var newTargetRequest: WorkbenchNewTargetRequest?
    private(set) var isCreatingTarget = false

    let dbPool: DatabasePool
    /// Every owner write, one after another (board #670, see Edits).
    @ObservationIgnored private let writes = SerialWrites()
    /// The comment composers' one-send-at-a-time guard.
    let pendingWrites = PendingWrites()
    /// The description save under way per target, until its draft settled.
    private var savingDescriptions: [Int: (task: Task<Bool, Never>, draft: DescriptionDraft)] = [:]
    /// The last status or card move queued per target, until it settled.
    @ObservationIgnored private var queuedPlacements: [Int: (placement: Placement, token: Int)] = [:]
    @ObservationIgnored private var placementToken = 0
    private let preferences: WorkbenchBoardPreferences
    private var fingerprint = ""
    private var pollTask: Task<Void, Never>?

    /// The owner's status and card moves go through it (nil: a board made
    /// without the app's tower; such a move fails with the daemon's sentence).
    @ObservationIgnored private let tower: (any TowerSending)?

    init(dbPool: DatabasePool, projectID: Int64, defaults: UserDefaults = .standard, tower: (any TowerSending)? = nil) {
        self.dbPool = dbPool
        self.projectID = projectID
        self.tower = tower
        let preferences = WorkbenchBoardPreferences(workbenchID: projectID, defaults: defaults)
        self.preferences = preferences
        mode = preferences.mode
        boardScopeID = preferences.boardScopeID
        lanesMode = preferences.lanesMode
        storedFoldedLanes = preferences.foldedLanes
    }

    // MARK: - Loading

    func load() {
        do {
            let pid = projectID
            let requestedPath = panelPath
            let (board, columns, path, comments, images, asks, history, stamp) = try dbPool.read { db in
                let board = try WorkbenchQueries.board(db, projectID: pid)
                // A target gone from the board leaves the path: the panel
                // falls back to the nearest surviving entry, or closes.
                let path = requestedPath.filter { WorkbenchBoardOutline.find($0, in: board) != nil }
                let selected = path.last.map(Int64.init)
                return (
                    board,
                    try WorkbenchQueries.boardColumns(db, projectID: pid),
                    path,
                    try selected.map { try WorkbenchQueries.comments(db, targetID: $0) } ?? [],
                    try selected.map { try WorkbenchQueries.images(db, targetID: $0) } ?? [],
                    try selected.map { try OwnerAskQueries.targetAsks(db, projectID: pid, targetID: $0) } ?? [],
                    try selected.map { Array(try TargetQueries.statusHistory(db, targetID: $0).reversed()) } ?? [],
                    try Self.fingerprint(db, projectID: pid)
                )
            }
            roots = board
            boardColumns = columns
            panelPath = path
            dropDescriptionDrafts(notOn: board)
            selectedComments = comments
            selectedImages = images
            selectedAsks = asks
            selectedHistory = history
            loadedTargetID = path.last
            fingerprint = stamp
        } catch {
            errorMessage = "Could not load the board: \(error.localizedDescription)"
            if panelPath.last != loadedTargetID {
                selectedComments = []
                selectedImages = []
                selectedAsks = []
                selectedHistory = []
                loadedTargetID = panelPath.last
            }
        }
    }

    /// A draft whose target left the board has nowhere to be saved: it is
    /// dropped, said once, so neither a switch nor a later save raises the
    /// error again.
    private func dropDescriptionDrafts(notOn board: [WorkbenchBoardNode]) {
        let gone = descriptionDrafts.keys.filter { WorkbenchBoardOutline.find($0, in: board) == nil }.sorted()
        guard !gone.isEmpty else { return }
        gone.forEach { descriptionDrafts[$0] = nil }
        let labels = gone.map(WorkbenchTargetNumber.label).joined(separator: ", ")
        errorMessage = "Dropped the unsaved description of \(labels): no longer on this board."
    }

    /// Reloads when anything on this project's board changed since the last
    /// load, including writes from another process. Returns whether it reloaded.
    @discardableResult
    func refreshIfChanged() -> Bool {
        let pid = projectID
        guard let current = try? dbPool.read({ try Self.fingerprint($0, projectID: pid) }),
              current != fingerprint else { return false }
        load()
        return true
    }

    func startPolling(every interval: Duration = .seconds(5)) {
        guard pollTask == nil else { return }
        pollTask = Task { [weak self] in
            while !Task.isCancelled {
                try? await Task.sleep(for: interval)
                guard !Task.isCancelled, let self else { return }
                self.refreshIfChanged()
                self.onPollTick?()
            }
        }
    }

    func stopPolling() {
        pollTask?.cancel()
        pollTask = nil
    }

    /// Counts plus the latest timestamps of everything the board renders. Any
    /// agent write (a new target, a status move, a comment, a resolve, a read
    /// mark) changes at least one of them. The archive setting and the Archive
    /// Now stamp (board #415) are in it too, so a change applies at once; a
    /// target that merely ages into the archive leaves at the next reload
    /// (spec 2026-10-04 decision 10, v1 limit).
    nonisolated private static func fingerprint(_ db: Database, projectID: Int64) throws -> String {
        let targets = try Row.fetchOne(
            db,
            sql: "SELECT COUNT(*), MAX(updated_at) FROM targets WHERE project_id = ?",
            arguments: [projectID]
        )
        let comments = try Row.fetchOne(
            db,
            sql: """
                SELECT COUNT(*), MAX(created_at), MAX(read_at),
                       SUM(CASE WHEN status = 'open' THEN 1 ELSE 0 END)
                FROM project_comments WHERE project_id = ?
                """,
            arguments: [projectID]
        )
        // Rows are only inserted and deleted, never updated: count + max id
        // changes with every attach and detach.
        let images = try Row.fetchOne(
            db,
            sql: "SELECT COUNT(*), MAX(id) FROM project_target_images WHERE project_id = ?",
            arguments: [projectID]
        )
        // An ask changes status (answered, delivered, withdrawn) in place:
        // the open count and the latest stamps move with it.
        let asks = try Row.fetchOne(
            db,
            sql: """
                SELECT COUNT(*), MAX(id), SUM(CASE WHEN status = 'open' THEN 1 ELSE 0 END),
                       MAX(answered_at), MAX(delivered_at)
                FROM owner_asks WHERE project_id = ? AND \(OwnerAskQueries.notInSpecLoop("owner_asks"))
                """,
            arguments: [projectID]
        )
        let archive = try Row.fetchOne(
            db,
            sql: "SELECT archive_after_days, archived_through, board_hidden_statuses FROM projects WHERE id = ?",
            arguments: [projectID]
        )
        // The column definition (board #267, at most 20 rows): a column
        // edit on the Kanban, from this window or another, re-lays it.
        let columns = try Row.fetchOne(
            db,
            sql: """
                SELECT group_concat(id || ':' || position || ':' || title || ':' || description, char(31))
                FROM (SELECT * FROM workbench_board_columns WHERE project_id = ? ORDER BY id)
                """,
            arguments: [projectID]
        )
        return [targets, comments, images, asks, archive, columns].map { $0?.description ?? "" }.joined(separator: "|")
    }

    // MARK: - Selection

    /// A board click (or the Session view's `boardFocus` handoff): the
    /// panel opens `targetID` on a fresh path; nil closes it.
    func select(_ targetID: Int?) {
        open(targetID.map { [$0] } ?? [])
    }

    /// The panel's parent link or a sub-task click: `targetID` opens on top
    /// of the path, so "‹" returns. The open target itself adds no entry,
    /// and a target already on the path cuts the path back to it (task →
    /// parent → the same task again leaves `[task]`), so a path never holds
    /// an id twice and "‹" never walks a loop.
    func push(_ targetID: Int) {
        guard panelPath.last != targetID else { return }
        if let index = panelPath.firstIndex(of: targetID) {
            open(Array(panelPath.prefix(through: index)))
        } else {
            open(panelPath + [targetID])
        }
    }

    /// "‹": back to the previous entry. A no-op on a path of one.
    func back() {
        guard canGoBack else { return }
        open(Array(panelPath.dropLast()))
    }

    /// Every panel navigation: the new path, the description editor of the
    /// target left behind saved (a focus loss), a fresh read, and the open
    /// target's agent comments marked read. The error row starts empty, so
    /// only the target just left can put an error under the next one. Both
    /// writes are queued, never awaited: the panel moves at once.
    private func open(_ path: [Int]) {
        let leaving = selectedTargetID
        panelPath = path
        errorMessage = nil
        if let leaving, leaving != path.last { descriptionWrite(for: leaving) }
        load()
        guard let node = selectedNode, node.unreadForOwner > 0 else { return }
        let pid = projectID
        let id = node.target.id
        let pool = dbPool
        writes.start { [weak self] in
            do {
                try await pool.write { db in
                    try WorkbenchQueries.markAgentCommentsRead(db, projectID: pid, targetID: Int64(id))
                }
                self?.load()
            } catch {
                // The badge stays: roots were not reloaded, so unreadForOwner is
                // unchanged. Said only under the target it was for.
                guard let self, self.selectedTargetID == id else { return }
                self.errorMessage = "Could not mark comments read: \(error.localizedDescription)"
            }
        }
    }

    /// Closes the side panel. Unlike `select(nil)` it keeps `errorMessage`:
    /// a failed write from the panel (rename, status, comment) moves to the
    /// board's banner instead of vanishing with the panel.
    func closeDetail() {
        if let id = selectedTargetID { descriptionWrite(for: id) }
        panelPath = []
        selectedComments = []
        selectedImages = []
        selectedAsks = []
        selectedHistory = []
        load()
    }

    /// The board's error banner is dismissed by the owner: a poll reload
    /// does not clear it, so a failed drop's message stays until read.
    func dismissError() {
        errorMessage = nil
    }

    func toggle(_ targetID: Int) {
        if collapsed.contains(targetID) {
            collapsed.remove(targetID)
        } else {
            collapsed.insert(targetID)
        }
    }

    // MARK: - Scope

    /// Enters the group `id` (Open group, the list's Open Group, a path bar
    /// step); nil returns to the whole board. An id that is no group on
    /// this board changes nothing; an archived group with Archive off and no
    /// search is refused with a message. The panel stays as it is. A scope
    /// entered under a search follows the stale rule once the search is
    /// cleared (an archived one shows the board root, its id kept).
    /// - Returns: whether `id` is the scope now.
    @discardableResult
    func enterScope(_ id: Int?) -> Bool {
        guard let id else {
            boardScopeID = nil
            return true
        }
        if id == scopeNode?.target.id { return true }
        guard WorkbenchBoardScope.resolve(id, in: roots, showArchived: showArchived, query: searchText).node != nil else {
            if WorkbenchBoardScope.resolve(id, in: roots, showArchived: true).node != nil {
                errorMessage = "This group is archived. Turn on Archive to open it."
            }
            return false
        }
        boardScopeID = id
        return true
    }

    /// A lane header double-click: its first click opened the group in the
    /// panel, so entering the group closes that panel again (ruling R15);
    /// a panel open on another target stays.
    /// - Returns: whether `id` is the scope now.
    @discardableResult
    func enterLane(_ id: Int) -> Bool {
        guard enterScope(id) else { return false }
        if selectedTargetID == id { closeDetail() }
        return true
    }

    /// One Esc anywhere in the pane (spec 2026-10-06 Part 4): the panel
    /// closes first; with it closed Esc leaves one scope level; at the
    /// board root it does nothing.
    /// - Returns: whether it did anything.
    @discardableResult
    func escape() -> Bool {
        if selectedTargetID != nil {
            closeDetail()
            return true
        }
        guard scopeNode != nil else { return false }
        leaveScope()
        return true
    }

    /// "✕ Leave group" and Esc with the panel closed: one level up, to the
    /// scope's parent group or, from a top-level group, the whole board.
    func leaveScope() {
        boardScopeID = scopePath.dropLast().last?.target.id
    }

    // MARK: - Lanes

    /// The folded ones among `lanes` (the board on screen); a remembered id
    /// that is no longer a lane is ignored, never dropped from storage.
    func foldedLaneIDs(in lanes: [WorkbenchBoardKanban.Lane]) -> Set<Int> {
        storedFoldedLanes.intersection(lanes.map(\.id))
    }

    /// The lane header's chevron: folds or opens the lane, remembered per
    /// project. Stale ids already stored stay stored.
    func toggleLane(_ laneID: Int) {
        if storedFoldedLanes.remove(laneID) == nil { storedFoldedLanes.insert(laneID) }
        preferences.foldedLanes = storedFoldedLanes
    }

    /// "✓ N done — show" and its "Hide done": this lane's Done only.
    func toggleLaneDone(_ laneID: Int) {
        if unfoldedDoneLanes.remove(laneID) == nil { unfoldedDoneLanes.insert(laneID) }
    }

    // MARK: - Edits
    //
    // Every owner write awaits the writer in this view model's one chain
    // (board #670): the board never freezes while the daemon holds the
    // database, two edits land in the order they were made, and the board
    // reloads only once a write landed. The `…Write` functions queue a write
    // synchronously and hand back its task (nil when nothing is written), so
    // a drop handler or a panel move can start one without awaiting it; the
    // async functions await it and answer whether it was written.

    /// The panel's status menu: the selected task. A group's status follows
    /// its sub-tasks (PROJ-05) and is never written from the panel.
    func setStatus(_ status: String) {
        guard let node = selectedNode, node.children.isEmpty else { return }
        statusWrite(status, for: node.target.id)
    }

    /// A kanban card dropped into another lane's column: refused, and said
    /// so — the column highlighted as a target, so a silent no-op reads as
    /// a bug.
    func refuseCrossLaneDrop() {
        errorMessage = "A card moves within its own lane — use Move to… to change its group."
    }

    /// The one status writer — the detail menu and a kanban drop alike. A
    /// status equal to the current one (a drop into the card's own column),
    /// a status the board does not offer, and a target not on this board
    /// write nothing.
    /// - Returns: whether a status was written (a failed write sets `errorMessage`).
    @discardableResult
    func setStatus(_ status: String, for id: Int) async -> Bool {
        await statusWrite(status, for: id)?.value ?? false
    }

    @discardableResult
    private func statusWrite(_ status: String, for id: Int) -> Task<Bool, Never>? {
        guard WorkbenchBoardCard.editableStatuses.contains(status),
              let current = WorkbenchBoardOutline.find(id, in: roots) else { return nil }
        // A move still queued is what the card will read: compared with that,
        // so todo → done → todo picked quickly writes the last pick too.
        let after = queuedPlacements[id]?.placement.status ?? current.target.status
        guard after != status else { return nil }
        // The rollup (PROJ-05) may move the target's parents in the same
        // write; they are the owner's doing too, so they never notify.
        return placementWrite(id, Placement(status: status, columnID: nil), "change the status",
                              command: .targetsSetStatus) {
            TargetStatusRequest(requestID: $0, id: Int64(id), status: status)
        }
    }

    /// Where a status or card move queued for a target leaves it.
    private struct Placement: Equatable {
        let status: String
        /// The defined column, nil for the status's implicit one.
        let columnID: Int64?
    }

    /// A status or card move, remembered as the target's placement until it
    /// settled (unless a later move replaced it), so the next pick compares
    /// with it rather than with the board read before it was queued. Go
    /// writes it (`targets.set_status` / `targets.set_column`, #1170 Task 12)
    /// as the owner's (PROJ-06), with the PROJ-05 rollup in the same write;
    /// every target it names and every parent it rolled up
    /// (`WorkbenchOwnerWrite.touched`) is reported to `onOwnerWrite`, so none
    /// notifies. The press's key is the target and its placement: picking
    /// the same move again after a failure with no answer re-sends the same
    /// request_id.
    private func placementWrite<Params: Encodable & Sendable>(
        _ id: Int,
        _ placement: Placement,
        _ what: String,
        command: TowerCommand,
        _ params: @escaping (String) -> Params
    ) -> Task<Bool, Never> {
        placementToken += 1
        let token = placementToken
        queuedPlacements[id] = (placement, token)
        let tower = tower
        let key = "board|\(id)|\(placement.status)|\(placement.columnID.map(String.init) ?? "")"
        return writes.start { [weak self] () async -> Bool in
            defer {
                if self?.queuedPlacements[id]?.token == token { self?.queuedPlacements[id] = nil }
            }
            do {
                guard let tower else { throw TowerWriteError(TowerText.daemonDown) }
                let result: TargetStatusResult = try await tower.perform(command, key: key, params)
                guard let self else { return true }
                self.errorMessage = nil
                let write = WorkbenchOwnerWrite(result, target: Int64(id))
                for touched in write.touched { self.onOwnerWrite?(self.projectID, .target(touched)) }
                self.load()
                return true
            } catch {
                guard let self else { return false }
                self.errorMessage = "Could not \(what): \(error.localizedDescription)"
                // Go's refusal (a card deleted elsewhere, a column of
                // another status): the board as it is now.
                self.load()
                return false
            }
        }
    }

    /// A Kanban drop on `column`, or the panel's column menu (board #267):
    /// an implicit column is a plain status move (`setStatus`, today's
    /// path); a defined one writes its status and column together. A drop
    /// on the card's own column, a group and a target not on this board
    /// write nothing.
    /// - Returns: whether the card moved (a failed write sets `errorMessage`).
    @discardableResult
    func moveCard(_ id: Int, to column: WorkbenchBoardKanban.Column) async -> Bool {
        await moveCard(id, status: column.status, columnID: column.columnID)
    }

    @discardableResult
    func moveCard(_ id: Int, status: String, columnID: Int64?) async -> Bool {
        await cardWrite(id, status: status, columnID: columnID)?.value ?? false
    }

    /// A Kanban drop: true when the card's move was started (the drop is
    /// accepted); the write lands after it, a failure says why.
    func dropCard(_ id: Int, on column: WorkbenchBoardKanban.Column) -> Bool {
        cardWrite(id, status: column.status, columnID: column.columnID) != nil
    }

    private func cardWrite(_ id: Int, status: String, columnID: Int64?) -> Task<Bool, Never>? {
        guard let columnID else { return statusWrite(status, for: id) }
        guard WorkbenchBoardCard.editableStatuses.contains(status),
              let current = WorkbenchBoardOutline.find(id, in: roots), current.children.isEmpty else { return nil }
        if let queued = queuedPlacements[id]?.placement {
            // A move still queued: the card will be there (see statusWrite).
            guard queued != Placement(status: status, columnID: columnID) else { return nil }
        } else {
            let shown = BoardColumnLayout.effectiveColumn(
                status: current.target.status, columnID: current.boardColumnID, def: boardColumns
            )
            guard current.target.status != status || shown?.id != columnID else { return nil }
        }
        return placementWrite(id, Placement(status: status, columnID: columnID), "move the card",
                              command: .targetsSetColumn) {
            TargetColumnRequest(requestID: $0, id: Int64(id), status: status, columnID: columnID)
        }
    }

    /// The defined column `node` shows in, nil for its status's implicit
    /// one (the panel's status label and its column menu's check).
    func shownColumn(of node: WorkbenchBoardNode) -> WorkbenchBoardColumnDef? {
        BoardColumnLayout.effectiveColumn(status: node.target.status, columnID: node.boardColumnID, def: boardColumns)
    }

    /// Nests a target under another one, or moves it to the top level when
    /// `parentID` is nil (board #186) — the list's drag and drop and the
    /// "Move to…" menu. A move the board does not allow (`canMove`) writes
    /// nothing. The new parent is expanded once the move landed, so the
    /// moved target stays in view.
    /// - Returns: whether the target moved (a failed write sets `errorMessage`).
    @discardableResult
    func move(_ id: Int, under parentID: Int?) async -> Bool {
        await moveWrite(id, under: parentID)?.value ?? false
    }

    /// The list's drop: true when the move was started.
    func dropTarget(_ id: Int, under parentID: Int?) -> Bool {
        moveWrite(id, under: parentID) != nil
    }

    private func moveWrite(_ id: Int, under parentID: Int?) -> Task<Bool, Never>? {
        guard WorkbenchBoardOutline.canMove(id, under: parentID, in: roots) else {
            // A drop onto its own sub-target is a refusal worth saying; a drop
            // onto itself or its current parent is a quiet no-op.
            if let parentID, parentID != id, let node = WorkbenchBoardOutline.find(id, in: roots),
               WorkbenchBoardOutline.find(parentID, in: [node]) != nil {
                errorMessage = TargetParentCycleError(id: Int64(id), parentID: Int64(parentID)).errorDescription
            }
            return nil
        }
        let pid = projectID
        // Both the old and the new parent chain may roll up (PROJ-05); those
        // are the owner's doing too, so they never notify.
        let body: @Sendable (Database) throws -> [Int64] = { db in
            let before = try WorkbenchQueries.statuses(db, projectID: pid)
            try WorkbenchQueries.moveTarget(db, projectID: pid, targetID: Int64(id), parentID: parentID.map(Int64.init))
            let after = try WorkbenchQueries.statuses(db, projectID: pid)
            return after.filter { before[$0.key] != $0.value }.map(\.key).sorted()
        }
        let expandParent: () -> Void = { [weak self] in
            if let parentID { self?.collapsed.remove(parentID) }
        }
        return startWrite("move the target", target: id, onSuccess: expandParent, body)
    }

    // MARK: - Delete

    /// Deletes a target through `removeTarget`, one delete per target at a
    /// time and in turn with the board's other writes. Its sub-targets move
    /// to the top level (`ON DELETE SET NULL`); its unsaved drafts go with
    /// it, unannounced — the owner deleted it. The delete and every parent
    /// the rollup moved (PROJ-05) are reported as the owner's write; the
    /// parent is read inside the write, since an agent or a write queued
    /// earlier may have moved the target since the board last loaded.
    /// - Returns: whether the target is gone. A failure sets `errorMessage`.
    ///   A failed image cleanup still returns true and says so; so does an
    ///   unreadable reply after exit 0 (the delete ran) and a target deleted
    ///   elsewhere meanwhile, which is not reported as the owner's write.
    @discardableResult
    func deleteTarget(_ id: Int) async -> Bool {
        guard !deletingTargetIDs.contains(id) else { return false }
        guard let removeTarget else {
            errorMessage = "Could not delete the target: the watchtower CLI is not available."
            return false
        }
        deletingTargetIDs.insert(id)
        defer { deletingTargetIDs.remove(id) }
        let cachedParent = WorkbenchBoardOutline.find(id, in: roots)?.target.parentId.map(Int64.init)
        return await writes.run { [weak self] () async -> Bool in
            guard let self else { return false }
            let target = Int64(id)
            // A failed read falls back to the board's parent.
            let parent: Int64?
            do {
                parent = try await self.dbPool.read { db in
                    try Int64.fetchOne(db, sql: "SELECT parent_id FROM targets WHERE id = ?", arguments: [target])
                }
            } catch {
                parent = cachedParent
            }
            let before = await self.chainStatuses(parent)
            var filesFailure: String?
            do {
                let result = try await removeTarget(target)
                if !result.filesOK { filesFailure = result.filesError.isEmpty ? "unknown error" : result.filesError }
            } catch is DecodingError {
                // The command exited 0: the target is gone, its reply unreadable.
            } catch {
                guard await self.targetGone(target) else {
                    self.load()
                    // After the reload, whose own notices this replaces.
                    self.errorMessage = "Could not delete the target: \(error.localizedDescription)"
                    return false
                }
                // Deleted elsewhere meanwhile: what the owner asked for, not their write.
                self.dropDrafts(id)
                self.errorMessage = nil
                self.load()
                return true
            }
            self.dropDrafts(id)
            self.errorMessage = nil
            self.onOwnerWrite?(self.projectID, .target(target))
            let after = await self.chainStatuses(parent)
            for changed in after.keys.sorted() where before[changed] != after[changed] {
                self.onOwnerWrite?(self.projectID, .target(changed))
            }
            self.load()
            if let filesFailure {
                let number = WorkbenchTargetNumber.label(id)
                self.errorMessage = "Deleted \(number), but could not remove its stored images: \(filesFailure)"
            }
            return true
        }
    }

    private func dropDrafts(_ id: Int) {
        descriptionDrafts[id] = nil
        commentDrafts[id] = nil
    }

    /// Whether `id` is no longer in the database; false on a failed read.
    private func targetGone(_ id: Int64) async -> Bool {
        let exists = try? await dbPool.read { db in
            try Bool.fetchOne(db, sql: "SELECT EXISTS(SELECT 1 FROM targets WHERE id = ?)", arguments: [id])
        }
        return exists == false
    }

    // MARK: - New target

    /// The header's New Task opens under the current scope (the board root
    /// outside one); a card's New Sub-task under that card.
    func beginNewTarget(under parentID: Int? = nil) {
        newTargetRequest = WorkbenchNewTargetRequest(parentID: parentID ?? scopeNode?.target.id)
    }

    /// The statuses a new target may start in (AI-14 §2): the open work
    /// columns, never review, blocked or closed.
    static let newTargetStatuses: Set<String> = ["todo", "in_progress"]

    /// The New Task panel's column chip (AI-14 §2): the board's To Do and
    /// In Progress columns as the Kanban lays them out — a status without
    /// defined columns its implicit one. The first, a To Do column, is the
    /// default: the column a new target lands in without a write.
    var newTargetColumns: [BoardColumnSlot] {
        BoardColumnLayout.slots(boardColumns, occupiedStatuses: [], showDismissed: false)
            .filter { Self.newTargetStatuses.contains($0.status) }
    }

    /// The New Task panel's parent picker: the board's open targets in board
    /// order with their depth, narrowed by `query` (the board search's rules,
    /// a match keeping its ancestors). Closed and archived targets stay out.
    func newTargetParents(matching query: String) -> [WorkbenchBoardRow] {
        WorkbenchBoardOutline.rows(roots, collapsed: [], showDone: false, showArchived: false, query: query)
            .filter { !$0.node.archived && !["done", "dismissed"].contains($0.node.target.status) }
    }

    /// The parent picker's Return: the first listed target that itself
    /// matches `query` — never an ancestor kept for context. A blank query
    /// picks nothing.
    func newTargetParentPick(matching query: String) -> WorkbenchBoardRow? {
        guard let search = WorkbenchBoardSearch(query) else { return nil }
        return newTargetParents(matching: query).first { search.matches($0.node.target) }
    }

    /// Creates a target through `addTarget`, then reports it and every parent
    /// the rollup moved (PROJ-05) as the owner's write and expands the parent.
    /// A `column` other than the default one is written right after, through
    /// the Kanban drop's write. Then the sheet closes and the new target
    /// opens — unless `keepOpen` (the panel's Create more), which leaves the
    /// request and the selection alone.
    /// - Returns: whether the target was created (a refusal or failure sets
    ///   `errorMessage` and keeps the sheet's text). A failed column write
    ///   after the creation still returns true — the target exists — and
    ///   sets `errorMessage` to "Created #N, but could not move it to …"
    ///   with the write's reason, after the new target opened.
    @discardableResult
    func createTarget(
        title rawTitle: String,
        intent rawIntent: String,
        priority: String,
        parentID: Int?,
        column: BoardColumnSlot? = nil,
        keepOpen: Bool = false
    ) async -> Bool {
        let title = rawTitle.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !title.isEmpty, !isCreatingTarget else { return false }
        guard title.unicodeScalars.count <= WorkbenchNewTargetRequest.titleLimit else {
            errorMessage = "The title is longer than \(WorkbenchNewTargetRequest.titleLimit) characters."
            return false
        }
        guard WorkbenchBoardCard.editablePriorities.contains(priority) else { return false }
        if let column, !Self.newTargetStatuses.contains(column.status) { return false }
        guard let addTarget else {
            errorMessage = "Could not create the target: the watchtower CLI is not available."
            return false
        }
        isCreatingTarget = true
        defer { isCreatingTarget = false }
        let parent = parentID.map(Int64.init)
        let before = await chainStatuses(parent)
        let newID: Int64
        do {
            newID = try await addTarget(title, rawIntent.trimmingCharacters(in: .whitespacesAndNewlines), priority, parent)
        } catch is DecodingError {
            // The command exited 0, so the target may well exist: a retry
            // could add it twice.
            newTargetRequest = nil
            load()
            errorMessage = "Could not read the new target's id — check the board before adding it again."
            return false
        } catch {
            errorMessage = "Could not create the target: \(error.localizedDescription)"
            return false
        }
        errorMessage = nil
        onOwnerWrite?(projectID, .target(newID))
        // Only the new target's parent chain: an agent's change elsewhere on
        // the board meanwhile is not the owner's.
        let after = await chainStatuses(parent)
        for id in after.keys.sorted() where before[id] != after[id] {
            onOwnerWrite?(projectID, .target(id))
        }
        if let parentID { collapsed.remove(parentID) }
        load()
        let columnFailure = await placeNewTarget(Int(newID), in: column)
        if !keepOpen {
            newTargetRequest = nil
            select(Int(newID))
        }
        // After `select`, whose `open` clears the message.
        if let columnFailure, let column {
            let number = WorkbenchTargetNumber.label(Int(newID))
            errorMessage = "Created \(number), but could not move it to \(column.title): \(columnFailure)"
        }
        return true
    }

    /// Writes a new target's `column` through the Kanban drop's write
    /// (`cardWrite`). The default column writes nothing (the write compares
    /// with where the target already shows).
    /// - Returns: why the write failed, nil when it landed or had nothing
    ///   to write.
    private func placeNewTarget(_ id: Int, in column: BoardColumnSlot?) async -> String? {
        guard let column else { return nil }
        guard WorkbenchBoardOutline.find(id, in: roots) != nil else {
            // The reload after the creation failed: the board does not
            // show the new target yet, so nothing can be compared or moved.
            return errorMessage ?? "the board did not reload"
        }
        guard let write = cardWrite(id, status: column.status, columnID: column.columnID) else { return nil }
        guard !(await write.value) else { return nil }
        let message = errorMessage ?? "the write failed"
        // Keep the move's reason, not its "Could not … :" lead.
        for lead in ["Could not move the card: ", "Could not change the status: "] where message.hasPrefix(lead) {
            return String(message.dropFirst(lead.count))
        }
        return message
    }

    /// `parentID` and its ancestors' statuses (empty at the top level or on
    /// a failed read): the chain the new child may roll up (PROJ-05).
    private func chainStatuses(_ parentID: Int64?) async -> [Int64: String] {
        guard let parentID else { return [:] }
        return (try? await dbPool.read { db in
            var statuses = try WorkbenchQueries.ancestorStatuses(db, of: parentID)
            statuses[parentID] = try String.fetchOne(db, sql: "SELECT status FROM targets WHERE id = ?", arguments: [parentID])
            return statuses
        }) ?? [:]
    }

    func setPriority(_ priority: String) {
        guard let id = selectedTargetID, WorkbenchBoardCard.editablePriorities.contains(priority) else { return }
        startWrite("change the priority") { db in
            _ = try WorkbenchOwnerWrites.setPriority(db, targetID: Int64(id), priority: priority)
            return []
        }
    }

    /// The panel's Folder menu: nil = the home folder.
    func setFolder(_ folderID: Int64?) {
        guard let id = selectedTargetID else { return }
        startWrite("change the folder") { db in
            _ = try WorkbenchOwnerWrites.setFolder(db, targetID: Int64(id), folderID: folderID)
            return []
        }
    }

    func rename(_ text: String) {
        let title = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let id = selectedTargetID, !title.isEmpty else { return }
        startWrite("rename the target") { db in
            try TargetQueries.updateText(db, id: id, text: title)
            return []
        }
    }

    /// The description write behind the panel's editor
    /// (`saveDescription(for:)`) on `id`, the target the editor was opened on
    /// — after a move that is the target the panel left (`open`,
    /// `closeDetail`), never the new one; a late focus loss there saves
    /// nothing (`saveDescriptionOnFocusLoss`). Nil = the open target. The
    /// text is trimmed like a rename; a description unchanged once trimmed
    /// writes nothing.
    ///
    /// `original` is the description the editor opened with: a draft equal
    /// to it (once trimmed) writes nothing, even when the agent changed the
    /// description meanwhile, and a changed draft over a description that
    /// moved since then writes nothing either — checked by the write itself
    /// (`updateIntent(_:id:intent:ifUnchangedFrom:)`), so an agent write the
    /// poll has not seen yet counts too. The editor keeps the draft and
    /// `errorMessage` says so, naming the target.
    /// - Returns: whether the description is saved, so the editor keeps the
    ///   owner's draft on a failure (`errorMessage` says why).
    @discardableResult
    func saveIntent(_ text: String, original: String, for id: Int? = nil) async -> Bool {
        switch intentWrite(text, original: original, for: id) {
        case .saved: return true
        case .refused: return false
        case .writing(let task): return await task.value
        }
    }

    /// What `intentWrite` made of a save: nothing left to write, refused
    /// before writing (`errorMessage` says why), or a write under way.
    private enum IntentSave {
        case saved
        case refused
        case writing(Task<Bool, Never>)
    }

    private func intentWrite(_ text: String, original: String, for id: Int?) -> IntentSave {
        let intent = text.trimmingCharacters(in: .whitespacesAndNewlines)
        // Nothing open and no editor's target: nothing to save, nothing to say.
        guard let id = id ?? selectedTargetID else { return .refused }
        let label = WorkbenchTargetNumber.label(id)
        guard let node = WorkbenchBoardOutline.find(id, in: roots) else {
            errorMessage = "Could not save the description of \(label): it is no longer on this board."
            return .refused
        }
        if intent == original.trimmingCharacters(in: .whitespacesAndNewlines) { return .saved }
        guard node.target.intent != intent else { return .saved }
        let conflict: (Error) -> String? = { error in
            guard error is TargetIntentConflictError else { return nil }
            return "The description of \(label) changed while you were editing. "
                + "Copy your text, press Esc and edit again."
        }
        return .writing(startWrite("save the description of \(label)", target: id, failure: conflict) { db in
            try TargetQueries.updateIntent(db, id: id, intent: intent, ifUnchangedFrom: original)
            return []
        })
    }

    /// Whether `id`'s description save waits for the writer.
    func isSavingDescription(_ id: Int) -> Bool {
        savingDescriptions[id] != nil
    }

    /// The open editor on `id`, nil when its description is not being edited.
    func descriptionDraft(for id: Int) -> DescriptionDraft? {
        descriptionDrafts[id]
    }

    /// A click on the description (or Add a description): opens the editor
    /// on `id` with its description as shown. An editor already open there
    /// keeps its draft; a target not on the board opens nothing.
    func beginDescriptionEdit(_ id: Int) {
        guard descriptionDrafts[id] == nil, let node = WorkbenchBoardOutline.find(id, in: roots) else { return }
        descriptionDrafts[id] = DescriptionDraft(text: node.target.intent, original: node.target.intent)
    }

    /// Typing in the editor on `id`; ignored with no editor open there.
    func setDescriptionDraft(_ text: String, for id: Int) {
        descriptionDrafts[id]?.text = text
    }

    /// Esc in the editor: the draft is dropped, nothing is written.
    func cancelDescriptionEdit(_ id: Int) {
        descriptionDrafts[id] = nil
    }

    /// ⌘↩, a focus loss on the open target, or the panel leaving `id`
    /// (`open`, `closeDetail`): `saveIntent` with the text the editor
    /// opened with. A saved draft closes the editor; a failed one stays on
    /// its own target (`errorMessage` says why), unless the target is gone
    /// and there is nothing left to save it to. One save per editor at a
    /// time: a save asked for while one waits for the writer follows it,
    /// with the draft as it is then — text typed meanwhile, over the
    /// description just saved — so neither a second ⌘↩ nor a panel move or
    /// close loses it.
    /// - Returns: whether nothing is left unsaved — true with no editor open.
    @discardableResult
    func saveDescription(for id: Int) async -> Bool {
        await descriptionWrite(for: id).value
    }

    @discardableResult
    private func descriptionWrite(for id: Int) -> Task<Bool, Never> {
        if let running = savingDescriptions[id] {
            return Task { [self] in
                let saved = await running.task.value
                // A failed save of the very draft still open is not retried:
                // it would fail the same way behind its own error.
                if !saved, descriptionDrafts[id] == running.draft { return false }
                return await descriptionWrite(for: id).value
            }
        }
        guard let draft = descriptionDrafts[id] else { return Task { true } }
        let write: Task<Bool, Never>
        switch intentWrite(draft.text, original: draft.original, for: id) {
        case .saved:
            descriptionDrafts[id] = nil
            return Task { true }
        case .refused:
            if WorkbenchBoardOutline.find(id, in: roots) == nil { descriptionDrafts[id] = nil }
            return Task { false }
        case .writing(let task):
            write = task
        }
        let saving = Task { [self] in
            let saved = await write.value
            savingDescriptions[id] = nil
            settleDescriptionDraft(id, sent: draft, saved: saved)
            return saved && descriptionDrafts[id] == nil
        }
        savingDescriptions[id] = (saving, draft)
        return saving
    }

    /// After a save of `sent`: a landed one closes the editor, unless the
    /// owner typed on meanwhile — that text stays, now over the description
    /// just stored. A failed one keeps the draft, unless its target is gone.
    private func settleDescriptionDraft(_ id: Int, sent: DescriptionDraft, saved: Bool) {
        guard let current = descriptionDrafts[id] else { return }
        if saved {
            let stored = sent.text.trimmingCharacters(in: .whitespacesAndNewlines)
            descriptionDrafts[id] = current.text == sent.text
                ? nil : DescriptionDraft(text: current.text, original: stored)
        } else if WorkbenchBoardOutline.find(id, in: roots) == nil {
            descriptionDrafts[id] = nil
        }
    }

    /// The editor's focus loss and the pane leaving the screen: saves `id`
    /// only while it is the open target. Once the panel moved on or closed,
    /// `open` and `closeDetail` already saved it, and the editor's late
    /// end-of-editing must not retry a failed save behind the error row.
    func saveDescriptionOnFocusLoss(for id: Int) {
        guard id == selectedTargetID else { return }
        descriptionWrite(for: id)
    }

    /// An Asks row in the panel: `show` is `WorkbenchesViewModel.showAsk`,
    /// the "Waiting for you" stack row's path, so a click never starts an
    /// agent. When it opens nothing, the panel's error row says why.
    /// - Parameter failure: the reason, a full sentence shown as is — never
    ///   prefixed here (the asks' `loadErrors`: "That ask no longer
    ///   exists.", "Could not load the ask: …"; the board view's own "Could
    ///   not open the ask: …"). Nil reads as the ask being gone.
    func openAsk(
        _ askID: Int64,
        show: (Int64, Int64) async -> Bool,
        failure: () -> String? = { nil }
    ) async {
        guard await !show(askID, projectID) else { return }
        errorMessage = failure() ?? "This ask is gone."
    }

    /// The composer's send: the open target's own draft, cleared once the
    /// comment is saved — and only if it still holds the text that went
    /// out; a failed write keeps it (`errorMessage` says why). One comment
    /// per target at a time (`isSendingComment`).
    /// - Returns: whether the comment was written.
    @discardableResult
    func sendCommentDraft() async -> Bool {
        guard let id = selectedTargetID else { return false }
        let sent = commentDraft
        guard await addComment(sent) else { return false }
        if commentDrafts[id] == sent { commentDrafts[id] = nil }
        return true
    }

    /// A comment on the open target is being written: its send is disabled.
    var isSendingComment: Bool {
        selectedTargetID.map { pendingWrites.isPending(Self.commentKey($0)) } ?? false
    }

    private static func commentKey(_ id: Int) -> String { "comment:\(id)" }

    /// - Returns: whether the comment was written, so the composer keeps the
    ///   owner's draft on a failure (`errorMessage` says why).
    @discardableResult
    func addComment(_ body: String) async -> Bool {
        let text = body.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let id = selectedTargetID, !text.isEmpty else { return false }
        let pid = projectID
        let written = await pendingWrites.run(Self.commentKey(id)) {
            await startWrite("add the comment", target: id) { db in
                _ = try WorkbenchOwnerWrites.addComment(db, projectID: pid, targetID: Int64(id), body: text)
                return []
            }.value
        }
        return written ?? false
    }

    /// - Returns: whether the reply was written, so the thread keeps the
    ///   owner's draft on a failure (`errorMessage` says why).
    @discardableResult
    func reply(to rootID: Int64, body: String) async -> Bool {
        let text = body.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty else { return false }
        return await startWrite("reply") { db in
            _ = try WorkbenchOwnerWrites.reply(db, to: rootID, body: text)
            return []
        }.value
    }

    func setThreadStatus(rootID: Int64, status: String) {
        startWrite("update the thread") { db in
            try WorkbenchQueries.setStatus(db, commentID: rootID, status: status)
            return []
        }
    }

    /// Returns once every write queued so far has landed or failed, its
    /// reload and hooks done (tests; a synchronous caller queued it) — and
    /// every description save has settled its draft, which it does after its
    /// write landed, in its own task.
    func writesSettled() async {
        await writes.idle()
        while let saving = savingDescriptions.values.first {
            _ = await saving.task.value
            await writes.idle()
        }
    }

    /// Every owner write goes through here, queued in the chain right away:
    /// the write, then the hook, then a reload, all once it landed. The hook
    /// fires only after the write succeeded — for the target the write
    /// touched (`target`, the one selected when it was asked for unless the
    /// caller names another, e.g. a kanban drop) and for every target the
    /// body returns (the parents a rollup moved). `failure` may word an
    /// error itself; nil falls back to "Could not …".
    @discardableResult
    private func startWrite(
        _ what: String,
        target: Int? = nil,
        failure: @escaping (Error) -> String? = { _ in nil },
        onSuccess: @escaping () -> Void = {},
        onSettled: @escaping () -> Void = {},
        _ body: @escaping @Sendable (Database) throws -> [Int64]
    ) -> Task<Bool, Never> {
        let touched = target ?? selectedTargetID
        let pool = dbPool
        return writes.start { [weak self] () async -> Bool in
            defer { onSettled() }
            do {
                let rolledUp = try await pool.write(body)
                guard let self else { return true }
                self.errorMessage = nil
                if let id = touched { self.onOwnerWrite?(self.projectID, .target(Int64(id))) }
                for id in rolledUp { self.onOwnerWrite?(self.projectID, .target(id)) }
                onSuccess()
                self.load()
                return true
            } catch {
                guard let self else { return false }
                self.errorMessage = failure(error) ?? "Could not \(what): \(error.localizedDescription)"
                // Drop a card deleted elsewhere now rather than on the next poll
                // (this `load()` keeps `errorMessage`); from this board a
                // `wrongWorkbench` means a row that is gone. A refused
                // description shows the newer text the same way.
                if error is TargetNotFoundError || error is TargetIntentConflictError
                    || (error as? WorkbenchQueryError) == .wrongWorkbench { self.load() }
                return false
            }
        }
    }
}
