import Foundation
import WatchtowerKit
import WatchtowerSync

/// One write the phone shows at tap time before the replica does (live link R5): a moved or re-prioritised card, a
/// new target, a comment, an answered ask, an automation run. Keyed by the action id; marked pending until the replica shows the
/// expected effect. The echo (mailbox zone) and the slice record (data zone) arrive in either order, so the echo
/// alone never clears one.
struct PendingOverlay: Equatable, Identifiable {
    enum Kind: Equatable {
        case create, comment, status, priority, askAnswer, automationRun
    }

    /// What the replica shows once the write is applied.
    enum Expected: Equatable {
        case create(workbenchID: Int64, parentID: Int64?, title: String, priority: WorkbenchTargetPriority)
        /// On a target (`entityID`), or a reply under the root comment `entityID`.
        case comment(body: String, isReply: Bool)
        case status(WorkbenchTargetStatus)
        case priority(WorkbenchTargetPriority)
        /// The ask (`entityID`) is no longer open; `label` names the answer sent ("Approved", the picked options),
        /// nil when it has no option to name.
        case askAnswer(label: String?)
        /// The automation (`entityID`) of `workbenchID` shows a run: it reads running, or its last run is not the one
        /// it showed at the tap (`lastRunAt`, the tower's clock).
        case automationRun(workbenchID: Int64, lastRunAt: Date?)
    }

    /// The tower's `applied` echo: when it came, the new record's id (`target_id` / `comment_id`) for a create.
    struct Echo: Equatable {
        let at: Date
        let createdID: Int64?
        /// The written value the write was first judged against (an overlay not judged yet learns it at its next
        /// pass): a different value after the echo means the change was overtaken.
        var baseline: Seen?
    }

    /// The value a change writes (a target's status or priority, an ask's status, an automation's state and last
    /// run) as one reconcile pass saw it; nil inside: the replica had no record. Only that value, so an unrelated
    /// change of the record (comments, progress, the other field) never reads as overtaken.
    struct Seen: Equatable {
        let record: AnyHashable?
    }

    /// After an `applied` echo whose effect never shows, the overlay goes. The tower made the change, so the overlay
    /// shows the truth while the slice is late (a phone offline right after the echo); a newer record of the entity
    /// clears it at once (overtaken), so this bounds only a slice that never comes (#2576). The Kit's
    /// `AOHOverlayMatcher` owns the value, so a workspace's overlay and this one never drift apart.
    static let appliedWait: TimeInterval = AOHOverlayMatcher.appliedWait
    /// With no echo for this long and no outbox row still queued (a withdrawn row, a save that never landed) the
    /// overlay goes. While its row waits in the outbox (the tower asleep) it stays: the row's own end (an echo, a
    /// refusal, the 24 h silent-pending sweep) settles it (#2576).
    static let expiry: TimeInterval = AOHOverlayMatcher.expiry
    /// After its queued row goes with no echo yet (the outbox drops an applied row before its echo reaches the
    /// book), the overlay waits this long for the echo before `expiry` can drop it.
    static let echoGrace: TimeInterval = 30

    let actionID: String
    let hubID: String
    /// The target, ask or root comment the write changes; nil for a create.
    let entityID: Int64?
    let expected: Expected
    /// The tap.
    let createdAt: Date
    var echo: Echo?
    /// The entity's written value when the write was first judged, about the tap (change kinds): the echo's baseline, so a
    /// record that came before the echo and differs from it reads as overtaken.
    var seen: Seen?
    /// A create's or comment's same-content records that predate the tap, learnt at its first pass: only a newer
    /// one hides the overlay.
    var earlierMatches: Set<Int64>?
    /// Its outbox row was still pending at the last reconcile pass: the write is queued for the tower, so no expiry.
    var queued = false
    /// When a pass first found its queued row gone with no echo yet.
    var leftQueueAt: Date?

    var id: String { actionID }

    var kind: Kind {
        switch expected {
        case .create: .create
        case .comment: .comment
        case .status: .status
        case .priority: .priority
        case .askAnswer: .askAnswer
        case .automationRun: .automationRun
        }
    }

    /// Today's captions: "Waiting for your tower" while no echo came and the heartbeat is stale, else "Sending…"
    /// (an applied write waits only for its slice record).
    func caption(macOnline: Bool) -> BoardWriteRow.State {
        .sending(echo == nil && !macOnline ? BoardWriteText.waitingForMac : BoardWriteText.sending)
    }

    /// When a pass next drops it by time alone: `appliedWait` after the echo, else `expiry` after the tap (and at
    /// least `echoGrace` after its queued row went); nil while its row is queued in the outbox.
    var deadline: Date? {
        if let echo { return echo.at.addingTimeInterval(Self.appliedWait) }
        guard !queued else { return nil }
        let expires = createdAt.addingTimeInterval(Self.expiry)
        return leftQueueAt.map { max(expires, $0.addingTimeInterval(Self.echoGrace)) } ?? expires
    }
}

/// One tower's overlays (one per `HubSession`, so towers never mix). Written by the board writer and the ask
/// answerer at tap time and by the outbox's applied echoes; read by the replica model, whose every snapshot passes
/// through `reconcile` (spec R5's rules). In memory only: a relaunch starts empty and today's pending rows show.
///
/// Writes to one field (a target's status or priority, an ask's answer) are kept in tap order, the order the tower
/// applies them in, and follow one rule: the newest is the one shown, and only the oldest is judged against the
/// replica. A newer write is never cleared before every older one is settled, so a value the replica still shows
/// (a reversal) cannot clear it while an older value is on its way. A write that leaves without being applied (its
/// save threw, a refusal, no echo in time) just leaves: the newest one left is shown and judged like any other.
@MainActor
final class OverlayBook {
    let hubID: String
    /// Every overlay, a hidden create or comment (its record already showing, unconfirmed) included; oldest first.
    private(set) var overlays: [PendingOverlay] = []
    /// The hidden creates and comments of the last `reconcile`, each with the record that shows for it: their
    /// pending rows do not show where that record does.
    private(set) var matched: [String: Int64] = [:]
    /// Records a confirmed create or comment took (its echo named them), kept while another write of that kind is
    /// outstanding, so a twin with the same content never takes one.
    private var confirmed = Claims(targets: [], comments: [])
    /// Called after `add` and `receiveEcho`: the replica model reconciles again.
    var onChange: (() -> Void)?

    /// Tap time per action, kept past its overlay (the slice may clear it before the echo) until the echo or the
    /// overlay's expiry: `confirm_ms` is tap → applied echo.
    private var taps: [String: (kind: ActionKind, at: Date)] = [:]
    private let recordConfirm: (ActionKind, Int, Date) -> Void

    /// `recordConfirm(kind, ms, at)`: a tap → `applied` echo timing, stamped when the echo arrived (spec R7).
    init(hubID: String, recordConfirm: @escaping (ActionKind, Int, Date) -> Void = { _, _, _ in }) {
        self.hubID = hubID
        self.recordConfirm = recordConfirm
    }

    /// An overlay of this tower.
    func overlay(actionID: String, entityID: Int64?, expected: PendingOverlay.Expected, createdAt: Date) -> PendingOverlay {
        PendingOverlay(actionID: actionID, hubID: hubID, entityID: entityID, expected: expected, createdAt: createdAt)
    }

    /// Adds a write's overlay at the tap; it shows at once, in place of an older write to the same field.
    func add(_ overlay: PendingOverlay) {
        guard overlay.hubID == hubID, !overlays.contains(where: { $0.actionID == overlay.actionID }) else { return }
        overlays.append(overlay)
        taps[overlay.actionID] = (Self.actionKind(overlay), overlay.createdAt)
        onChange?()
    }

    /// Takes back the overlay of a write that was never queued (its save threw); the newest older write to the
    /// field still in the book shows again.
    func remove(actionID: String) {
        taps[actionID] = nil
        guard overlays.contains(where: { $0.actionID == actionID }) else { return }
        overlays.removeAll { $0.actionID == actionID }
        onChange?()
    }

    /// One value several writes can set: a target's status or priority, an ask's answer.
    private struct Field: Hashable {
        let entityID: Int64
        let kind: PendingOverlay.Kind
    }

    /// The field a change writes; nil for a create or a comment, which never replace one another.
    private static func field(_ overlay: PendingOverlay) -> Field? {
        guard let entity = overlay.entityID, [.status, .priority, .askAnswer].contains(overlay.kind) else { return nil }
        return Field(entityID: entity, kind: overlay.kind)
    }

    /// The outbox's echo of one of this tower's actions: `applied` keeps the new record's id and times the tap; a
    /// refusal (also seen in the replica as a failed row) drops the overlay at once. Other actions are not ours.
    /// The tower handles a field's writes in tap order, so an `applied` echo also stands for the echo of each older
    /// write to that field that has none yet: none of them outlives it.
    func receiveEcho(_ action: ActionRequestPayload, now: Date) {
        switch action.status {
        case .applied:
            if let tap = taps.removeValue(forKey: action.id) {
                recordConfirm(tap.kind, Int((now.timeIntervalSince(tap.at) * 1000).rounded()), now)
            }
            guard let index = overlays.firstIndex(where: { $0.actionID == action.id }), overlays[index].echo == nil else { return }
            let key = overlays[index].kind == .comment ? "comment_id" : "target_id"
            var createdID: Int64?
            if case let .integer(id)? = action.result?[key] { createdID = id }
            overlays[index].echo = PendingOverlay.Echo(at: now, createdID: createdID, baseline: overlays[index].seen)
            if let field = Self.field(overlays[index]) {
                for older in overlays[..<index].indices where overlays[older].echo == nil && Self.field(overlays[older]) == field {
                    overlays[older].echo = PendingOverlay.Echo(at: now, createdID: nil, baseline: overlays[older].seen)
                }
            }
        case .failed, .expired, .cancelled:
            taps[action.id] = nil
            guard overlays.contains(where: { $0.actionID == action.id }) else { return }
            overlays.removeAll { $0.actionID == action.id }
        case .pending, .received, .held:
            return
        }
        onChange?()
    }

    /// Applies spec R5 to `snapshot` (the replica, no overlays applied): drops each overlay the replica already
    /// shows, refused, overtaken or out of time; returns the ones to show, oldest first. Of a field's writes only
    /// the oldest is judged against the replica (the others wait for it, and go only refused or out of time) and
    /// only the newest is returned.
    func reconcile(with snapshot: WorkbenchReplicaSnapshot, now: Date) -> [PendingOverlay] {
        let refused = Set(snapshot.pending.filter { $0.state == .failed }.map(\.id))
        let queued = Set(snapshot.pending.filter { $0.state == .pending }.map(\.id))
        var kept: [PendingOverlay] = []
        var hidden: [String: Int64] = [:]
        // A record an echo named belongs to that write, also after the write is done; each other record matches at
        // most one write.
        var claims = Claims(
            targets: confirmed.targets.union(overlays.filter { $0.kind == .create }.compactMap { $0.echo?.createdID }),
            comments: confirmed.comments.union(overlays.filter { $0.kind == .comment }.compactMap { $0.echo?.createdID }))
        // Per field: the newest write kept, and whether an older one is still unsettled.
        var newest: [Field: String] = [:]
        for var overlay in overlays {
            let isQueued = queued.contains(overlay.actionID)
            if overlay.queued, !isQueued, overlay.echo == nil { overlay.leftQueueAt = now }
            overlay.queued = isQueued
            guard !refused.contains(overlay.actionID), overlay.deadline.map({ now < $0 }) ?? true else { continue }
            let field = Self.field(overlay)
            if let field, newest[field] != nil {
                newest[field] = overlay.actionID
                kept.append(overlay)
                continue
            }
            switch Self.state(of: &overlay, in: snapshot, claims: &claims) {
            case .done:
                if let id = overlay.echo?.createdID {
                    if overlay.kind == .create { confirmed.targets.insert(id) }
                    if overlay.kind == .comment { confirmed.comments.insert(id) }
                }
                continue
            case let .hidden(record):
                hidden[overlay.actionID] = record
                kept.append(overlay)
            case .live:
                if let field { newest[field] = overlay.actionID }
                kept.append(overlay)
            }
        }
        let shown = kept.filter { overlay in
            guard hidden[overlay.actionID] == nil else { return false }
            return Self.field(overlay).map { newest[$0] == overlay.actionID } ?? true
        }
        overlays = kept
        matched = hidden
        if !kept.contains(where: { $0.kind == .create }) { confirmed.targets = [] }
        if !kept.contains(where: { $0.kind == .comment }) { confirmed.comments = [] }
        taps = taps.filter { now.timeIntervalSince($0.value.at) < PendingOverlay.expiry }
        return shown
    }

    /// The earliest time a pass drops an overlay by time alone; nil without overlays.
    var nextDeadline: Date? {
        overlays.compactMap(\.deadline).min()
    }

    private enum State {
        /// `hidden`: the record that shows for the write.
        case live, hidden(Int64), done
    }

    /// Records already matched to a write in this pass, per kind.
    private struct Claims {
        var targets: Set<Int64>
        var comments: Set<Int64>
    }

    private static func state(
        of overlay: inout PendingOverlay, in snapshot: WorkbenchReplicaSnapshot, claims: inout Claims
    ) -> State {
        switch overlay.expected {
        case let .status(status):
            let target = snapshot.targets.first { $0.id == overlay.entityID }
            // With the status move's stamp: a tower-side A→B→A after the write still reads as overtaken.
            return change(
                &overlay, field: target.map { [AnyHashable($0.status), AnyHashable($0.lastStatusAt)] },
                shows: target.map { $0.status == status } ?? true)
        case let .priority(priority):
            let target = snapshot.targets.first { $0.id == overlay.entityID }
            return change(&overlay, field: target?.priority, shows: target.map { $0.priority == priority } ?? true)
        case .askAnswer:
            let ask = snapshot.asks.first { $0.id == overlay.entityID }
            return change(&overlay, field: ask?.status, shows: ask.map { $0.status != .open } ?? true)
        case let .automationRun(workbenchID, lastRunAt):
            let automation = snapshot.workbench(workbenchID)?.automations?.first { $0.id == overlay.entityID }
            return change(
                &overlay, field: automation.map { [AnyHashable($0.state), AnyHashable($0.lastRunAt)] },
                shows: automation.map { $0.state == .running || $0.lastRunAt != lastRunAt } ?? true)
        case let .create(workbenchID, parentID, title, _):
            let ids = snapshot.targets.map(\.id)
            let matches = snapshot.targets
                .filter { $0.workbenchID == workbenchID && $0.parentID == parentID && $0.text == title }
                .map(\.id)
            return created(&overlay, ids: ids, matches: matches, claimed: &claims.targets)
        case let .comment(body, isReply):
            let matches = snapshot.comments
                .filter { $0.body == body && (isReply ? $0.parentID == overlay.entityID : $0.targetID == overlay.entityID && $0.parentID == nil) }
                .map(\.id)
            return created(&overlay, ids: snapshot.comments.map(\.id), matches: matches, claimed: &claims.comments)
        }
    }

    /// A change of an existing entity: done once the replica shows it, or, after the echo, at a written value other
    /// than the one it was first judged against (overtaken, also when that record came before the echo); `appliedWait`
    /// is the deadline.
    private static func change<Field: Hashable>(_ overlay: inout PendingOverlay, field: Field?, shows: Bool) -> State {
        guard !shows else { return .done }
        let seen = PendingOverlay.Seen(record: field.map(AnyHashable.init))
        if overlay.seen == nil { overlay.seen = seen }
        if overlay.echo != nil {
            guard let baseline = overlay.echo?.baseline else {
                overlay.echo?.baseline = seen
                return .live
            }
            if baseline != seen { return .done }
        }
        return .live
    }

    /// A create or a comment: done once the echo's id has a record; before the echo, the oldest same-content
    /// record newer than the tap that no other write claimed hides it (no duplicate) until the echo confirms. Two
    /// writes with the same content need two records.
    private static func created(
        _ overlay: inout PendingOverlay, ids: [Int64], matches: [Int64], claimed: inout Set<Int64>
    ) -> State {
        if let echo = overlay.echo {
            guard let id = echo.createdID else { return .live }
            return ids.contains(id) ? .done : .live
        }
        let earlier = overlay.earlierMatches ?? Set(matches)
        overlay.earlierMatches = earlier
        guard let match = matches.filter({ !earlier.contains($0) && !claimed.contains($0) }).min() else { return .live }
        claimed.insert(match)
        return .hidden(match)
    }

    private static func actionKind(_ overlay: PendingOverlay) -> ActionKind {
        switch overlay.expected {
        case .create: .boardTargetCreate
        case let .comment(_, isReply): isReply ? .boardCommentReply : .boardCommentAdd
        case .status: .boardTargetStatus
        case .priority: .boardTargetPriority
        case .askAnswer: .askAnswer
        case .automationRun: .automationRun
        }
    }
}

extension PendingOverlay {
    /// The answer an `askAnswer` overlay sends; nil for any other kind or an answer with no option to name.
    var answerLabel: String? {
        if case let .askAnswer(label) = expected { return label }
        return nil
    }
}

extension WorkbenchReplicaSnapshot {
    /// This replica with `overlays` (a `reconcile` result) shown: a moved or re-prioritised target carries the
    /// requested value. New targets are not records yet: the board draws them from `overlays`; so does an answered
    /// ask's line. `matched`: the writes whose records already show (`OverlayBook.matched`), whose pending rows go.
    func applying(_ overlays: [PendingOverlay], matched: [String: Int64] = [:]) -> Self {
        var shown = self
        shown.overlays = overlays
        shown.matchedRecords = matched
        guard !overlays.isEmpty else { return shown }
        shown.targets = targets.map { target in
            overlays.reduce(target) { target, overlay in
                guard overlay.entityID == target.id else { return target }
                switch overlay.expected {
                case let .status(status): return target.overlaid(status: status)
                case let .priority(priority): return target.overlaid(priority: priority)
                default: return target
                }
            }
        }
        return shown
    }

    /// The newest shown overlay of a status or priority write on the target.
    func fieldOverlay(on targetID: Int64) -> PendingOverlay? {
        overlays.last { $0.entityID == targetID && [.status, .priority].contains($0.kind) }
    }

    /// The live overlay of a run of the automation: the tower took it, the slice does not show it yet.
    func runOverlay(_ automationID: Int64) -> PendingOverlay? {
        overlays.last { $0.kind == .automationRun && $0.entityID == automationID }
    }

    /// The live overlay of an answer to the ask: it is shown as sent.
    func answerOverlay(_ askID: Int64) -> PendingOverlay? {
        overlays.last { $0.kind == .askAnswer && $0.entityID == askID }
    }

    /// The ask's newest `ask_answer` row, unless a live answer overlay is newer (a resend after a refusal, before
    /// its row exists): then the overlay decides and this is nil.
    func answerRow(_ askID: Int64) -> PendingAction? {
        let entity = AskAnswerer.recordName(askID)
        guard let row = pending.last(where: { $0.action.kind == .askAnswer && $0.entityRecordName == entity }) else { return nil }
        if let overlay = answerOverlay(askID), overlay.actionID != row.id, overlay.createdAt > row.action.createdAt { return nil }
        return row
    }

    /// Today's caption of a write on its way ("Sending…" / "Waiting for your tower"), with the answer it sends
    /// after the meta separator when there is one (live link R5, mockup 6).
    static func sendingCaption(_ caption: String, answer label: String?) -> String {
        label.map { "\(caption) · \($0)" } ?? caption
    }
}
