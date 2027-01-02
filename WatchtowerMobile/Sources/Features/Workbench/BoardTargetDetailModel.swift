import Foundation
import WatchtowerKit
import WatchtowerSync

/// A board target's detail: breadcrumb, status and priority pickers,
/// progress, intent, branch and PR, sub-targets, linked sessions, open asks,
/// the comment threads and the phone's own writes not yet applied. An
/// archived target is read-only on the phone (a POC choice: Archive stays a
/// read view, though the hub would accept the writes).
struct BoardTargetDetailModel {
    struct Crumb: Equatable, Identifiable {
        let id: Int64
        let title: String
    }

    let id: Int64
    let target: WorkbenchTarget
    let title: String
    let statusLabel: String
    let row: BoardRowModel
    /// Ancestors, root first, as far as the replica has them.
    let breadcrumb: [Crumb]
    let isReadOnly: Bool
    let status: BoardFieldPicker<WorkbenchTargetStatus>
    let priority: BoardFieldPicker<WorkbenchTargetPriority>
    /// The phone's status and priority writes on this target.
    let writes: [BoardWriteRow]
    let intent: String
    let branch: String
    let pr: String
    /// The sub-targets shown: done ones only while `showDone` is on (an
    /// archived target shows all, as Archive does).
    let children: [BoardRowModel]
    /// The done sub-targets, shown or hidden: the Show done button's count
    /// (0 = no button; always 0 on an archived target).
    let doneChildCount: Int
    /// "0/2 · 1 archived": done over every sub-target listed here (done ones
    /// hidden by Show done too), then the archived ones the phone holds, then
    /// "N more on the Mac" for the rest of the Mac's `children_count`: the hub's
    /// board window can leave children out (open past 2000, archived past 90
    /// days or 500, `internal/hub/slices/sources/target.go`), so the rest is not
    /// necessarily archived (#1788). The header and the Sub-targets list show
    /// this one string; nil when there are none.
    let childCounter: String?
    /// "Sub-targets · 0/2 · 1 archived"; "Sub-targets" when there are none.
    let childrenHeader: String
    let sessions: [SessionRowModel]
    let asks: [WaitingCardModel]
    let asksHeaderTone = PhoneTone.waitingForYou
    let comments: [CommentRow]
    let thread: [ThreadItem]
    /// `BoardWriter.inFlight` when the model was built.
    private let inFlight: Set<String>

    /// `inFlight` is `BoardWriter.inFlight`: a field or composer whose send
    /// is still on its way to the outbox is locked like a pending one.
    /// `posted`: `BoardWriter.postedComments`, shown until their records arrive.
    init?(
        targetID: Int64,
        snapshot: WorkbenchReplicaSnapshot,
        now: Date,
        inFlight: Set<String> = [],
        showDone: Bool = false,
        posted: [PostedComment] = []
    ) {
        guard let target = snapshot.targets.first(where: { $0.id == targetID }) else { return nil }
        id = target.id
        self.target = target
        title = target.text
        statusLabel = target.column ?? BoardRowModel.statusLabel(target.status)
        row = BoardRowModel(target, snapshot: snapshot)
        breadcrumb = Self.breadcrumb(of: target, in: snapshot)
        isReadOnly = target.archived
        intent = target.intent
        branch = target.branch
        pr = target.pr

        let entity = SliceKind.workbenchTarget.recordName(id: String(target.id))
        self.inFlight = inFlight
        let statusSending = inFlight.contains(BoardWriter.key(.boardTargetStatus, entity))
        let prioritySending = inFlight.contains(BoardWriter.key(.boardTargetPriority, entity))
        let fieldWrites = BoardWriteRow.rows(in: snapshot, now: now) {
            $0.entityRecordName == entity && [.boardTargetStatus, .boardTargetPriority].contains($0.action.kind)
        }
        writes = fieldWrites
        func pendingRequest(_ kind: ActionKind) -> [String: JSONValue]? {
            fieldWrites.last { $0.isPending && $0.pending.action.kind == kind }?.pending.action.params
        }
        let pendingStatus = pendingRequest(.boardTargetStatus).flatMap { try? BoardTargetStatusParams(wireParams: $0).status }
        let pendingPriority = pendingRequest(.boardTargetPriority).flatMap { try? BoardTargetPriorityParams(wireParams: $0).priority }
        let isGroup = target.childrenCount > 0
        status = BoardFieldPicker(
            selection: pendingStatus ?? target.status,
            options: Self.options(WorkbenchTargetStatus.editable, keeping: pendingStatus ?? target.status),
            isEnabled: !target.archived && !isGroup && pendingStatus == nil && !statusSending,
            caption: isGroup ? BoardWriteText.groupCaption : nil
        )
        priority = BoardFieldPicker(
            selection: pendingPriority ?? target.priority,
            options: Self.options(WorkbenchTargetPriority.knownValues, keeping: pendingPriority ?? target.priority),
            isEnabled: !target.archived && pendingPriority == nil && !prioritySending,
            caption: nil
        )

        // A live target's archived children stay under Archive.
        let childTargets = snapshot.targets
            .filter { $0.parentID == target.id && $0.archived == target.archived }
            .sorted(by: BoardModel.boardOrder)
        let doneCount = childTargets.filter { $0.status == .done }.count
        let keepsDone = showDone || target.archived
        doneChildCount = target.archived ? 0 : doneCount
        children = childTargets.filter { keepsDone || $0.status != .done }.map { BoardRowModel($0, snapshot: snapshot) }
        let archivedHeld = target.archived ? 0 : snapshot.targets.filter { $0.parentID == target.id && $0.archived }.count
        childCounter = Self.childCounter(
            done: doneCount, listed: childTargets.count, archived: archivedHeld,
            more: target.childrenCount - childTargets.count - archivedHeld
        )
        childrenHeader = childCounter.map { "Sub-targets · \($0)" } ?? "Sub-targets"
        // Of a goal's sessions only the umbrella has the shield, as in the workbench's list.
        let withWatchman = Set(snapshot.watchmanSessions.filter { $0.armed && $0.umbrellaSessionID == 0 }.map(\.sessionID))
        sessions = target.sessionIDs.compactMap(snapshot.session).map {
            SessionRowModel($0, now: now, withWatchman: withWatchman.contains($0.id))
        }
        asks = snapshot.openAsks(in: target.workbenchID)
            .filter { $0.targetID == target.id }
            .map { WaitingCardModel($0, snapshot: snapshot, now: now) }

        let commentThread = Self.commentThread(of: target, entity: entity, in: snapshot, now: now, posted: posted)
        comments = commentThread.comments
        thread = commentThread.thread
    }

    /// Whether the composer's send is still on its way to the outbox: a
    /// comment on this target, or a reply under `replyRoot`.
    func composerSending(replyRoot: Int64?) -> Bool {
        let key = if let replyRoot {
            BoardWriter.key(.boardCommentReply, SliceKind.workbenchComment.recordName(id: String(replyRoot)))
        } else {
            BoardWriter.key(.boardCommentAdd, SliceKind.workbenchTarget.recordName(id: String(id)))
        }
        return inFlight.contains(key)
    }

    /// "done/listed", then "· N archived" and "· N more on the Mac" when
    /// some are; nil with no sub-target at all. `more` is the Mac's count
    /// less the ones the phone holds (a negative one, a replica ahead of the
    /// count, reads as none).
    static func childCounter(done: Int, listed: Int, archived: Int, more: Int = 0) -> String? {
        let more = max(0, more)
        guard listed + archived + more > 0 else { return nil }
        var parts = ["\(done)/\(listed)"]
        if archived > 0 { parts.append("\(archived) archived") }
        if more > 0 { parts.append("\(more) more on the tower") }
        return parts.joined(separator: " · ")
    }

    /// The editable values, plus the shown one when it is not among them
    /// (a snoozed target), so the picker always has its selection.
    private static func options<Value: Hashable>(_ editable: [Value], keeping shown: Value) -> [Value] {
        editable.contains(shown) ? editable : editable + [shown]
    }

    private static func breadcrumb(of target: WorkbenchTarget, in snapshot: WorkbenchReplicaSnapshot) -> [Crumb] {
        let board = snapshot.targets.filter { $0.workbenchID == target.workbenchID }
        let byID = Dictionary(board.map { ($0.id, $0) }) { first, _ in first }
        var crumbs: [Crumb] = []
        var seen: Set<Int64> = [target.id]
        var cursor = target.parentID.flatMap { byID[$0] }
        while let parent = cursor, seen.insert(parent.id).inserted {
            crumbs.insert(Crumb(id: parent.id, title: parent.text), at: 0)
            cursor = parent.parentID.flatMap { byID[$0] }
        }
        return crumbs
    }

    var toneUses: [ToneUse] {
        row.toneUses + children.flatMap(\.toneUses) + sessions.flatMap(\.toneUses) + asks.map(\.toneUse)
            + (asks.isEmpty ? [] : [ToneUse(element: "target \(id) waiting header", tone: asksHeaderTone, role: .waiting)])
    }
}
