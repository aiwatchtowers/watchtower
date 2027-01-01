import Foundation
import Observation
import os
import WatchtowerKit
import WatchtowerSync

/// "Who runs it" on the start form (#3675, mockup F).
enum SessionRunner: Hashable {
    case me, watchman
}

/// Why Watchman cannot be chosen; the ordinary start stays usable.
enum WatchmanStartBlock: Equatable {
    /// The tower does not know `watchman_start`.
    case oldHub
    /// The sentence naming what to allow.
    case missingGrant(String)
    case working(sessionID: Int64)

    /// The line under the choice.
    var text: String {
        switch self {
        case .oldHub: WatchmanPhoneText.updateHub
        case let .missingGrant(text): text
        case .working: WatchmanPhoneText.alreadyWorks
        }
    }

    var workingSession: Int64? {
        if case let .working(session) = self { session } else { nil }
    }

    /// `targetID`: nil without a target. A start needs the start grants and a hand-over's (typing, permission answers).
    static func of(
        targetID: Int64?, snapshot: WorkbenchReplicaSnapshot, grant: DeviceGrant?, startsTurnedOn: Bool
    ) -> Self? {
        // The goal's umbrella first: that one opens the Watchman view.
        let working = snapshot.watchmanSessions.filter { $0.armed && $0.targetID == targetID }
        if targetID != nil, let record = working.first(where: { $0.umbrellaSessionID == 0 }) ?? working.first {
            return .working(sessionID: record.sessionID)
        }
        guard snapshot.heartbeat?.capabilities?.watchmanStartOn == true else { return .oldHub }
        guard startsTurnedOn else { return .missingGrant(SessionStartText.turnedOff) }
        if grant == nil, let problem = snapshot.grantProblem {
            return .missingGrant(problem.text(snapshot.heartbeat?.macName ?? ""))
        }
        let grant = StartGrant(grant)
        let missing = [
            grant.permissionsAllowed ? nil : "permission answers",
            grant.typingAllowed ? nil : "typing",
            grant.startSessionsAllowed ? nil : "starting sessions"
        ].compactMap { $0 }
        return missing.isEmpty ? nil : .missingGrant(WatchmanPhoneText.missingGrant(missing))
    }
}

/// The Watchman part of an open start form: the project's choices, the goal and its draft, and a start the tower refused
/// before it ran anything. The form lives as long as the sheet; what was sent is kept by its outbox row.
@MainActor
@Observable
final class WatchmanStartModel {
    /// How the form reaches the outbox.
    struct Link {
        let send: @MainActor (_ id: String, _ entity: String?, _ params: [String: JSONValue]) async throws -> Void
        let withdraw: @MainActor (_ id: String) async -> Void
        let dismiss: @MainActor (_ id: String) -> Void
    }

    /// How long a draft is waited for, as on the hand-over sheet.
    static let draftWait = WatchmanSessionViewModel.draftWait

    let workbenchID: Int64
    private(set) var targetID: Int64?
    /// nil until the project's setup reached the phone: what to ask is not known before it.
    private(set) var form: WatchmanGoalForm?
    private(set) var setupUnreadable = false
    /// The target's goal is reached, by the last answer: a new one is drafted only on the owner's tap.
    private var isGoalReached = false
    /// "Write a new one.": over blank fields only.
    var isReached: Bool {
        guard isGoalReached, let form else { return false }
        return ([form.goal] + form.criteria.map(\.text)).allSatisfy { $0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }
    }

    /// Draft goal and criteria: without a target, for every reached goal, or after a draft that failed; else the
    /// target's draft came by itself.
    var offersDraft: Bool { targetID == nil || mayRedraft || form?.draft == .failed }
    private(set) var isClipped = false
    /// The line under a drafted goal.
    var draftNote: String? { isClipped ? WatchmanPhoneText.clippedDraft : nil }
    /// Why the tower did not start it; the form keeps what was typed.
    private(set) var refusal: String?

    /// The earlier start that filled the form: its task and images go with the next one.
    private(set) var kept: WatchmanStartParams?

    private struct Request {
        let id: String
        /// The task's text it was asked on; nil for a target's.
        let text: String?
    }

    @ObservationIgnored private var request: Request?
    @ObservationIgnored private var limit: Task<Void, Never>?
    @ObservationIgnored private var setup: WatchmanSetup?
    @ObservationIgnored private var refusedRow: String?
    /// A refusal seen before the project's setup.
    @ObservationIgnored private var waitingRefusal: PendingAction?
    /// A target's goal is asked for once, when the form first shows.
    @ObservationIgnored private var hasAsked = false
    /// Watchman is not chosen, or something blocks it: no draft goes out by itself until `show()` without it.
    @ObservationIgnored var holdsDrafts = false
    /// A refusal seen while `holdsDrafts` needs the goal's revision asked for again.
    @ObservationIgnored private var mustAsk = false
    /// Images the tower said it no longer has: they are never sent again from this form.
    @ObservationIgnored private(set) var refusedUploads: Set<String> = []
    @ObservationIgnored private var isOpen = true
    /// The target's goal was reached when last asked about: every later tap drafts a new one, the second one too.
    private var mayRedraft = false
    @ObservationIgnored var token: AnyObject?
    @ObservationIgnored private let link: Link
    @ObservationIgnored private let sleep: @Sendable (Duration) async throws -> Void

    init(
        workbenchID: Int64, targetID: Int64?, link: Link, sleep: @escaping @Sendable (Duration) async throws -> Void
    ) {
        self.workbenchID = workbenchID
        self.targetID = targetID
        self.link = link
        self.sleep = sleep
    }

    var isDrafting: Bool { form?.draft == .running }

    // MARK: - Setup

    /// The project's setup record. The open form keeps the choices it was built on; the next refusal takes the new ones.
    func receive(setup payload: Data?) {
        guard let payload else { return }
        do {
            setup = try WatchmanSetup.decode(payload: payload)
            setupUnreadable = false
        } catch {
            setupUnreadable = form == nil
            return
        }
        if let waitingRefusal {
            refused(waitingRefusal)
        } else if form == nil {
            makeForm()
        }
    }

    private func makeForm() {
        guard let setup else { return }
        let form = WatchmanGoalForm(setup: setup, targetText: nil, targetID: targetID ?? 0)
        if let kept { form.refill(from: kept) }
        self.form = form
    }

    /// The sheet shows Watchman's fields: a target's goal is asked for by itself, once. A kept start fills them already;
    /// then only a goal the target had is asked for, to learn its revision now.
    func show() {
        guard form != nil, !holdsDrafts, !hasAsked || mustAsk, let targetID, targetID > 0 else { return }
        let isWanted = mustAsk || kept?.revision != 0
        (hasAsked, mustAsk) = (true, false)
        guard isWanted else { return }
        ask(text: nil, redraft: false)
    }

    /// Another target, or none: a fresh form.
    func pick(targetID: Int64?) {
        guard targetID != self.targetID else { return }
        drop()
        self.targetID = targetID
        (kept, refusal, refusedRow, waitingRefusal) = (nil, nil, nil, nil)
        (isGoalReached, mayRedraft, isClipped, hasAsked, mustAsk) = (false, false, false, false, false)
        makeForm()
    }

    /// A start that is kept (its session is over): a new one, filled.
    func fill(from params: WatchmanStartParams) {
        drop()
        kept = params
        (isGoalReached, mayRedraft, isClipped, hasAsked, mustAsk) = (false, false, false, false, false)
        refusal = nil
        makeForm()
    }

    // MARK: - The draft

    /// The owner's Draft goal and criteria.
    func draftTapped(text: String?) {
        if targetID == nil, (text ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { return }
        ask(text: text, redraft: mayRedraft)
    }

    private func ask(text: String?, redraft: Bool) {
        guard let form, form.draft != .running, isOpen else { return }
        let request = Request(id: UUID().uuidString, text: targetID == nil ? text : nil)
        self.request = request
        isClipped = false
        form.startDraft()
        let entity = targetID.map(SessionStarter.targetRecordName)
        let params = WatchmanStartDraftParams(workbenchID: workbenchID, text: request.text, redraft: redraft)
        limit = Task { [weak self, link, sleep] in
            do {
                try await link.send(request.id, entity, try params.wireParams())
            } catch {
                self?.fail(request.id)
                return
            }
            guard self?.request?.id == request.id else { return await link.withdraw(request.id) }
            do { try await sleep(.seconds(Self.draftWait)) } catch { return }
            guard self?.request?.id == request.id else { return }
            self?.fail(request.id)
            await link.withdraw(request.id)
        }
    }

    private func fail(_ id: String) {
        guard request?.id == id else { return }
        request = nil
        form?.endDraft(.failed)
    }

    /// The task's text changed: an answer on the older one is dropped.
    func textChanged(_ text: String) {
        guard let request, let asked = request.text, asked != text else { return }
        drop()
    }

    /// Forgets the request on its way; its answer is not taken.
    private func drop() {
        limit?.cancel()
        limit = nil
        guard let request else { return }
        self.request = nil
        form?.endDraft(.none)
        Task { [link] in await link.withdraw(request.id) }
    }

    func receiveApplied(_ action: ActionRequestPayload) {
        guard isOpen, let request, action.id == request.id else { return }
        limit?.cancel()
        guard let answer = WatchmanStartDraft.decode(action.result) else { return fail(request.id) }
        self.request = nil
        isGoalReached = answer.reached
        mayRedraft = mayRedraft || answer.reached
        isClipped = answer.clipped
        form?.apply(answer)
    }

    // MARK: - The outbox's rows

    /// The draft's own refusal ends the draft; its row is not the owner's to retry.
    func receive(rows: [PendingAction]) {
        guard let request, rows.contains(where: { $0.id == request.id && $0.state == .failed }) else { return }
        limit?.cancel()
        fail(request.id)
        link.dismiss(request.id)
    }

    /// A start the tower refused before it ran anything: what was sent stays in the fields, with the choices the project
    /// asks for now. A goal that changed meanwhile is asked for again, so the next start names its revision.
    /// False for a row taken already.
    @discardableResult
    func refused(_ row: PendingAction) -> Bool {
        guard row.id != refusedRow, row.id != waitingRefusal?.id || setup != nil,
              var params = try? WatchmanStartParams(wireParams: row.action.params)
        else { return false }
        // Images the tower no longer has would refuse every next start as well.
        if row.reason == .attachmentMissing {
            refusedUploads.formUnion(params.uploadIDs)
            params.uploadIDs = []
        }
        drop()
        kept = params
        guard setup != nil else {
            waitingRefusal = row
            return true
        }
        (refusedRow, waitingRefusal) = (row.id, nil)
        let isStale = row.result?["code"] == .string("stale")
        refusal = isStale ? WatchmanPhoneText.goalChanged : SessionStartText.startFailure(row)
        makeForm()
        hasAsked = true
        guard targetID != nil, isStale || params.revision > 0 else { return true }
        mustAsk = true
        show()
        return true
    }

    // MARK: - Start

    /// Start is off until the goal and a criterion are there; without a target, the task (or images) too.
    func canStart(hasTask: Bool) -> Bool {
        form?.canSubmit == true && (targetID != nil || hasTask)
    }

    /// Why Start is off, under the fields.
    func startCaption(hasTask: Bool) -> String? {
        guard let form else { return setupUnreadable ? nil : WatchmanPhoneText.waitingForSetup }
        if !form.isFilled { return WatchmanPhoneText.needsGoalAndCriterion }
        if form.asksMerging, form.mergePick == nil { return WatchmanPhoneText.chooseMerging }
        return targetID == nil && !hasTask ? SessionStartText.describeTask : nil
    }

    func params(brief: String?, uploadIDs: [String]) -> WatchmanStartParams? {
        form?.startParams(workbenchID: workbenchID, brief: brief, uploadIDs: uploadIDs.filter { !refusedUploads.contains($0) })
    }

    /// The sheet is gone: nothing that comes later is taken.
    func close() {
        isOpen = false
        drop()
        token = nil
    }
}

/// One hub's open start forms: each gets the project's setup and its draft's answer.
@MainActor
final class WatchmanStartForms {
    private static let logger = Logger(subsystem: "com.watchtower.mobile", category: "watchman-start")

    /// Where the project's setup record comes from.
    var reading: WatchmanSetupReading?

    private struct Open {
        weak var model: WatchmanStartModel?
    }

    private let store: ReplicaStore
    private let outbox: ActionOutbox
    private let sleep: @Sendable (Duration) async throws -> Void
    private var open: [Open] = []

    init(
        store: ReplicaStore, outbox: ActionOutbox, sleep: @escaping @Sendable (Duration) async throws -> Void
    ) {
        (self.store, self.outbox, self.sleep) = (store, outbox, sleep)
    }

    func make(workbenchID: Int64, targetID: Int64?) -> WatchmanStartModel {
        let link = WatchmanStartModel.Link(
            send: { [outbox] id, entity, params in
                _ = try await outbox.enqueue(kind: .watchmanStartDraft, entityRecordName: entity, params: params, id: id)
            },
            withdraw: { [outbox] id in
                do {
                    _ = try await outbox.withdraw(actionID: id)
                } catch {
                    // The tower refuses it by its age.
                    Self.logger.warning("start draft not withdrawn: \(String(describing: type(of: error)), privacy: .public)")
                }
            },
            dismiss: { [store] id in
                do {
                    _ = try store.dismissAction(id: id)
                } catch {
                    Self.logger.warning("start draft not dismissed: \(String(describing: type(of: error)), privacy: .public)")
                }
            }
        )
        let model = WatchmanStartModel(workbenchID: workbenchID, targetID: targetID, link: link, sleep: sleep)
        model.token = reading?.observeSetup(workbenchID: workbenchID) { [weak model] in model?.receive(setup: $0) }
        open = open.filter { $0.model != nil } + [Open(model: model)]
        return model
    }

    func receiveApplied(_ action: ActionRequestPayload) {
        guard action.kind == .watchmanStartDraft else { return }
        open.forEach { $0.model?.receiveApplied(action) }
    }
}
