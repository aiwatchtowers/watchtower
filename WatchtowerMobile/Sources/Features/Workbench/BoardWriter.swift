import Foundation
import Observation
import os
import WatchtowerKit
import WatchtowerSync

/// Sends the phone's board writes (spec §5.2, §6.3) through the outbox:
/// status, priority, comments, replies and new targets, and resolves a
/// conflict; and runs of the workbench's automations (ask #692). `from_status`/`from_priority` are the value the
/// phone shows: the replica's, or a live overlay's once the Mac applied it (a pending write locks its field).
/// Each board write adds its optimistic overlay to the hub's `OverlayBook` (live link R5). Owned by `HubSession`.
///
/// A comment or reply the Mac applied stays in its thread
/// (`postedComments`) until the Mac's comment record reaches the replica:
/// the applied echo drops the pending row first (#1192).
///
/// One write per field (or per comment target) is in flight at a time
/// (`SendGuard`): a double tap never posts a non-idempotent comment twice
/// and two picks never stack on one field.
@MainActor
@Observable
final class BoardWriter {
    /// Queues an action under the given id (chosen at the tap, so its overlay shows first); returns that id.
    typealias Enqueue = (ActionKind, String?, [String: JSONValue], String) async throws -> String

    /// Keys (`BoardWriter.key`) of the sends still waiting for the outbox.
    var inFlight: Set<String> { sendGuard.inFlight }
    /// The comments and replies the Mac applied this run, newest last.
    private(set) var postedComments: [PostedComment] = []
    /// The new targets with images the Mac added this run (action ids): the New target sheet waits for its own.
    private(set) var appliedCreates: Set<String> = []

    @ObservationIgnored private static let logger = Logger(subsystem: "WatchtowerMobile", category: "BoardWriter")
    @ObservationIgnored private let sendGuard = SendGuard()
    @ObservationIgnored private let enqueue: Enqueue
    @ObservationIgnored private let remove: (String) throws -> Void
    /// The failed overlay rows of one kind on one entity (ids).
    @ObservationIgnored private let failedRows: (ActionKind, String) throws -> [String]
    /// The hub's optimistic overlays; nil: none (tests of other parts).
    @ObservationIgnored private let overlays: OverlayBook?
    /// The tap's time, an overlay's `createdAt`.
    @ObservationIgnored private let now: () -> Date

    init(
        enqueue: @escaping Enqueue,
        remove: @escaping (String) throws -> Void,
        failedRows: @escaping (ActionKind, String) throws -> [String] = { _, _ in [] },
        overlays: OverlayBook? = nil,
        now: @escaping () -> Date = { Date() }
    ) {
        self.enqueue = enqueue
        self.remove = remove
        self.failedRows = failedRows
        self.overlays = overlays
        self.now = now
    }

    /// The app's writer: actions through the outbox, Dismiss on the overlay row, each write's optimistic overlay
    /// in `overlays`.
    static func sending(
        through outbox: ActionOutbox, store: ReplicaStore, overlays: OverlayBook? = nil, now: @escaping () -> Date = { Date() }
    ) -> BoardWriter {
        BoardWriter(
            enqueue: { kind, entity, params, id in
                try await outbox.enqueue(kind: kind, entityRecordName: entity, params: params, id: id)
            },
            remove: { try store.dismissAction(id: $0) },
            failedRows: { kind, entity in
                try store.pendingActions(forEntity: entity)
                    .filter { $0.state == .failed && $0.action.kind == kind }
                    .map(\.id)
            },
            overlays: overlays,
            now: now
        )
    }

    /// An `applied` echo of a comment or reply: kept with the Mac's
    /// comment id until the record arrives. A new target with images: its
    /// action id. Other kinds are not ours.
    func receiveApplied(_ action: ActionRequestPayload, now: Date = Date()) {
        if action.kind == .boardTargetCreate, action.params["upload_ids"] != nil { appliedCreates.insert(action.id) }
        guard case let .integer(commentID)? = action.result?["comment_id"],
              let entity = action.entityID.flatMap(Int64.init),
              !postedComments.contains(where: { $0.commentID == commentID }) else { return }
        let posted: PostedComment
        switch action.kind {
        case .boardCommentAdd:
            guard let params = try? BoardCommentAddParams(wireParams: action.params) else { return }
            posted = PostedComment(commentID: commentID, targetID: entity, rootID: nil, body: params.body, postedAt: now)
        case .boardCommentReply:
            guard let params = try? BoardCommentReplyParams(wireParams: action.params) else { return }
            posted = PostedComment(commentID: commentID, targetID: nil, rootID: entity, body: params.body, postedAt: now)
        default:
            return
        }
        postedComments.removeAll { now.timeIntervalSince($0.postedAt) > PostedComment.keepFor }
        postedComments.append(posted)
    }

    /// The in-flight key of a kind on an entity (nil for a new target).
    nonisolated static func key(_ kind: ActionKind, _ entity: String?) -> String {
        "\(kind.rawValue)|\(entity ?? "")"
    }

    /// Asks the Mac to set the status; the shown value sends nothing.
    func setStatus(_ status: WorkbenchTargetStatus, on target: WorkbenchTarget) async throws {
        guard status != target.status else { return }
        let params = BoardTargetStatusParams(workbenchID: target.workbenchID, status: status, fromStatus: target.status)
        try await sendField(
            BoardTargetStatusParams.actionKind, Self.recordName(target), try params.wireParams(),
            expected: .status(status), on: target.id)
    }

    /// Asks the Mac to set the priority; the shown value sends nothing.
    func setPriority(_ priority: WorkbenchTargetPriority, on target: WorkbenchTarget) async throws {
        guard priority != target.priority else { return }
        let params = BoardTargetPriorityParams(workbenchID: target.workbenchID, priority: priority, fromPriority: target.priority)
        try await sendField(
            BoardTargetPriorityParams.actionKind, Self.recordName(target), try params.wireParams(),
            expected: .priority(priority), on: target.id)
    }

    /// Adds a comment to the target; whitespace only, or a comment already
    /// on its way, sends nothing (false).
    @discardableResult
    func addComment(_ body: String, on target: WorkbenchTarget) async throws -> Bool {
        guard let body = CommentDraft.trimmed(body) else { return false }
        let params = BoardCommentAddParams(workbenchID: target.workbenchID, body: body)
        return try await send(
            BoardCommentAddParams.actionKind, Self.recordName(target), try params.wireParams(),
            expected: .comment(body: body, isReply: false), on: target.id)
    }

    /// Replies under a thread's root (a resolved root too: the Mac reopens
    /// it); whitespace only, or a reply already on its way, sends nothing
    /// (false).
    @discardableResult
    func reply(_ body: String, toRoot rootID: Int64, workbenchID: Int64) async throws -> Bool {
        guard let body = CommentDraft.trimmed(body) else { return false }
        let params = BoardCommentReplyParams(workbenchID: workbenchID, body: body)
        return try await send(
            BoardCommentReplyParams.actionKind,
            SliceKind.workbenchComment.recordName(id: String(rootID)),
            try params.wireParams(),
            expected: .comment(body: body, isReply: true), on: rootID
        )
    }

    /// Asks the Mac to add the target under the action `id`; an empty title sends nothing (false). `failedID`: the
    /// refused create this one resends, whose row goes once this one is queued.
    @discardableResult
    func create(_ draft: NewBoardTargetDraft, id: String = UUID().uuidString, replacing failedID: String? = nil) async throws -> Bool {
        guard let params = try draft.params(), let title = CommentDraft.trimmed(draft.title) else { return false }
        let expected = PendingOverlay.Expected.create(
            workbenchID: draft.workbenchID, parentID: draft.parentID, title: title, priority: draft.priority)
        guard try await send(BoardTargetCreateParams.actionKind, nil, params, id: id, expected: expected, on: nil) else { return false }
        // The create is queued: a row that cannot go must not read as a failed send (the owner would add it twice).
        if let failedID {
            do {
                try remove(failedID)
            } catch {
                Self.logger.warning("refused create not removed: \(String(describing: type(of: error)), privacy: .public)")
            }
        }
        return true
    }

    /// Asks the Mac to run the automation now (ask #692). `confirmed`: the
    /// owner pressed Run in the phone's confirmation (a `confirm: true` recipe
    /// runs only with it). A second tap while this one is still being saved
    /// sends nothing (false); once queued, the screen shows the run as sending
    /// and offers no Run, and once applied as running until the slice shows the
    /// run (its overlay, #2576). Its older failed rows go once it is queued.
    /// `input`: the start form's values (#2683), nil for a recipe without one.
    @discardableResult
    func runAutomation(
        _ automation: WorkbenchAutomation, workbenchID: Int64, confirmed: Bool = false, input: [String: JSONValue]? = nil
    ) async throws -> Bool {
        let entity = Self.automationRecordName(automation.id)
        let stale = try failedRows(.automationRun, entity)
        let params = try AutomationRunParams(workbenchID: workbenchID, confirmed: confirmed, input: input).wireParams()
        let expected = PendingOverlay.Expected.automationRun(workbenchID: workbenchID, lastRunAt: automation.lastRunAt)
        guard try await send(.automationRun, entity, params, expected: expected, on: automation.id) else { return false }
        for id in stale {
            try remove(id)
        }
        return true
    }

    /// Dismiss on the Mac's refusal of a run.
    func dismissRun(_ failure: WorkbenchAutomationsModel.Failure) throws {
        try remove(failure.pending.id)
    }

    /// The `automation_run` entity: the hub reads the id after the hyphen.
    nonisolated static func automationRecordName(_ id: Int64) -> String {
        "automation-\(id)"
    }

    /// "Apply anyway" on a conflict: a new action with the same requested
    /// value and the Mac's current value as `from_*`; the failed row goes
    /// with the field's other failures. A row that is not a conflict does
    /// nothing.
    func applyAnyway(_ row: BoardWriteRow) async throws {
        guard let current = row.conflictCurrent, let entity = row.pending.entityRecordName else { return }
        let action = row.pending.action
        let params: [String: JSONValue]
        switch action.kind {
        case .boardTargetStatus:
            let request = try BoardTargetStatusParams(wireParams: action.params)
            params = try BoardTargetStatusParams(
                workbenchID: request.workbenchID, status: request.status, fromStatus: WorkbenchTargetStatus(rawValue: current)
            ).wireParams()
        case .boardTargetPriority:
            let request = try BoardTargetPriorityParams(wireParams: action.params)
            params = try BoardTargetPriorityParams(
                workbenchID: request.workbenchID, priority: request.priority, fromPriority: WorkbenchTargetPriority(rawValue: current)
            ).wireParams()
        default:
            return
        }
        try await sendField(
            action.kind, entity, params, expected: Self.expected(action.kind, params), on: action.entityID.flatMap(Int64.init))
    }

    /// Dismiss on a failed row, and No on a conflict.
    func dismiss(_ row: BoardWriteRow) throws {
        try remove(row.id)
    }

    /// A status or priority write: once it is queued, the field's older
    /// failed and conflict rows go, so a stale "apply anyway" can never
    /// send an older value over the newer one.
    private func sendField(
        _ kind: ActionKind,
        _ entity: String,
        _ params: [String: JSONValue],
        expected: PendingOverlay.Expected?,
        on entityID: Int64?
    ) async throws {
        let stale = try failedRows(kind, entity)
        guard try await send(kind, entity, params, expected: expected, on: entityID) else { return }
        for id in stale {
            try remove(id)
        }
    }

    /// Enqueues unless the same key is already in flight; returns whether
    /// it sent. A board write's overlay (`expected` on `entityID`, nil for a
    /// create) goes into the book at the tap, before the save, and comes out
    /// again if the save throws.
    private func send(
        _ kind: ActionKind,
        _ entity: String?,
        _ params: [String: JSONValue],
        id: String = UUID().uuidString,
        expected: PendingOverlay.Expected? = nil,
        on entityID: Int64? = nil
    ) async throws -> Bool {
        let tappedAt = now()
        return try await sendGuard.run(Self.key(kind, entity)) {
            let overlay = expected.flatMap { overlays?.overlay(actionID: id, entityID: entityID, expected: $0, createdAt: tappedAt) }
            if let overlay { overlays?.add(overlay) }
            do {
                _ = try await enqueue(kind, entity, params, id)
            } catch {
                if overlay != nil { overlays?.remove(actionID: id) }
                throw error
            }
        }
    }

    /// An "apply anyway" resend's expected effect.
    private static func expected(_ kind: ActionKind, _ params: [String: JSONValue]) -> PendingOverlay.Expected? {
        switch kind {
        case .boardTargetStatus: (try? BoardTargetStatusParams(wireParams: params)).map { .status($0.status) }
        case .boardTargetPriority: (try? BoardTargetPriorityParams(wireParams: params)).map { .priority($0.priority) }
        default: nil
        }
    }

    private static func recordName(_ target: WorkbenchTarget) -> String {
        SliceKind.workbenchTarget.recordName(id: String(target.id))
    }
}
