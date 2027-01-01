import Foundation
import WatchtowerE2ETesting
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// One hub's Watchman starts over a replica on disk and an ordered outbox, wired as the app wires them. Echoes come as
/// the tower's; `relaunch()` closes the replica and opens it again, as after the app was killed.
@MainActor
final class WatchmanStartHub {
    /// A demo target without a session.
    nonisolated static let targetID: Int64 = 432
    nonisolated static let target = StartSubject.target(targetID)
    nonisolated static let untargeted = StartSubject.untargeted(workbenchID: DemoSeed.acmeID)
    /// The session the tower starts.
    nonisolated static let sessionID: Int64 = 500
    /// The agents of the sessions the tests start: ones Watchman can take.
    nonisolated static let agents: [Int64: TerminalSessionState.Agent] = [sessionID: .claudeCode, 501: .claudeCode]

    nonisolated static let params = WatchmanStartParams(
        workbenchID: DemoSeed.acmeID, brief: "Start with the header row", goal: "The board exports as CSV",
        criteria: ["Tests pass", "The file opens in a spreadsheet"], revision: 2, autoMerge: "umbrella",
        reviews: WatchmanReviewChoices([.design: .me, .plan: .watchman]))

    let clock = MutableClock()
    let reading: WatchmanSetupFixture
    let sleeper = TickSleeper()
    private(set) var store: ReplicaStore
    private(set) var outbox: ActionOutbox
    private(set) var starter: SessionStarter
    private(set) var center: WatchmanSessionCenter
    private(set) var forms: WatchmanStartForms
    /// The board as the phone shows it.
    var targetsGone: Set<Int64> = []
    var targetsArchived: Set<Int64> = []
    /// A change to the demo's sessions, for a snapshot.
    var editSessions: (inout [TerminalSessionState]) throws -> Void = { _ in }
    private(set) var records: [Int64: WatchmanSession] = [:]
    /// The start sheets on the screen, by what they are for.
    private var sheets: [StartSubject: UUID] = [:]
    private let path: String
    private let inner = InMemoryCloudTransport()

    init(setup: WatchmanSetupFixture? = nil) async throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        path = folder.appendingPathComponent("replica.sqlite").path
        let setup = setup ?? WatchmanSetupFixture(value: "umbrella", source: "project")
        reading = setup
        let made = try Self.wire(path: path, inner: inner, clock: clock, sleeper: sleeper, reading: setup)
        (store, outbox, starter, center, forms) = (made.store, made.outbox, made.starter, made.center, made.forms)
        try await connect()
    }

    private struct Wired {
        let store: ReplicaStore
        let outbox: ActionOutbox
        let starter: SessionStarter
        let center: WatchmanSessionCenter
        let forms: WatchmanStartForms
    }

    private static func wire(
        path: String, inner: InMemoryCloudTransport, clock: MutableClock, sleeper: TickSleeper, reading: WatchmanSetupFixture
    ) throws -> Wired {
        let store = try TestPhone.replica(path: path)
        let now: @Sendable () -> Date = { clock.now }
        let outbox = ActionOutbox(
            transport: try TestPhone.transport(over: inner), store: store, deviceID: TestPhone.deviceID(), now: now)
        let forms = WatchmanStartForms(store: store, outbox: outbox) { try await sleeper.sleep($0) }
        forms.reading = reading
        return Wired(
            store: store, outbox: outbox,
            starter: .sending(through: outbox, store: store, now: { clock.now }, recordConfirm: { _, _ in }),
            center: WatchmanSessionCenter(store: store, outbox: outbox, now: { clock.now }, sleep: { _ in await untilCancelled() }),
            forms: forms)
    }

    private func connect() async throws {
        try await outbox.enableOrderedActions()
        await outbox.setHubID(TestE2E.hubID.uuidString)
        center.onRecords = { [weak starter] in starter?.receive(watchmanSessions: $0) }
        await outbox.setAppliedObserver { [weak starter, weak center, weak forms] action in
            Task { @MainActor in
                starter?.receiveApplied(action)
                center?.receiveApplied(action)
                forms?.receiveApplied(action)
            }
        }
    }

    /// The app is killed and opened again.
    func relaunch() async throws {
        try store.reader.close()
        let made = try Self.wire(path: path, inner: inner, clock: clock, sleeper: sleeper, reading: reading)
        (store, outbox, starter, center, forms) = (made.store, made.outbox, made.starter, made.center, made.forms)
        try await connect()
        for (subject, id) in sheets { starter.sheet(id, shows: subject) }
        try refresh()
    }

    // MARK: - The tower

    func pending() throws -> [PendingAction] { try store.pendingActions() }

    func rows(_ kind: ActionKind = .watchmanStart) throws -> [PendingAction] {
        try store.pendingActions().filter { $0.action.kind == kind }.sorted { ($0.actionSeq ?? 0) < ($1.actionSeq ?? 0) }
    }

    func row(_ kind: ActionKind = .watchmanStart) throws -> PendingAction {
        try XCTUnwrap(try rows(kind).last)
    }

    /// The tower's answer to `row`; `session`: the id its result names.
    func answer(
        _ row: PendingAction,
        _ status: ActionStatus,
        session: Int64? = nil,
        code: String? = nil,
        reason: ActionReason? = nil,
        message: String? = nil,
        more: [String: JSONValue] = [:]
    ) async throws {
        var echo = row.action
        echo.actionSeq = row.actionSeq
        echo.status = status
        echo.reason = reason
        echo.errorMessage = message
        var result = more
        if let session { result["session_id"] = .integer(session) }
        if let code { result["code"] = .string(code) }
        echo.result = result.isEmpty ? nil : result
        try await outbox.applyEcho(echo)
        try refresh()
    }

    /// Nothing final came for a day: the outbox takes `row` back. The hub's record says how far it got.
    func giveUp(_ row: PendingAction, after status: ActionStatus, session: Int64? = nil) async throws {
        _ = try await outbox.flush()
        var echo = row.action
        echo.actionSeq = row.actionSeq
        echo.status = status
        echo.result = session.map { ["session_id": .integer($0)] }
        if status != .pending {
            try await TestPhone.hub(over: inner).save([CloudRecordFactory.orderedRecord(
                for: echo, actionSeq: try XCTUnwrap(row.actionSeq), deviceID: TestE2E.deviceID, modifiedAt: clock.now)])
        }
        clock.advance(25 * 3_600)
        _ = try await outbox.sweepSilentPending()
        try refresh()
    }

    /// Watchman's record of a session, as the observation hands it in.
    /// `through`: armed and with the goal of this target above it, not its own.
    func publish(
        session: Int64 = sessionID,
        target: Int64 = targetID,
        armed: Bool,
        goal: String? = params.goal,
        reachedAt: Date? = nil,
        through parent: Int64? = nil
    ) throws {
        records[session] = WatchmanSession(
            sessionID: session, targetID: target, armed: armed, since: armed ? clock.now : nil,
            armedTargetID: parent ?? 0,
            goal: goal.map { .init(targetID: parent ?? target, text: $0, revision: 1, reachedAt: reachedAt, criteria: [], decisions: []) },
            merging: .stored(.umbrella), reviews: nil, progress: nil)
        try refresh()
    }

    func refresh() throws {
        let pending = try store.pendingActions()
        let kinds = WatchmanSessionViewModel.kinds
        center.receive(.init(
            records: records, agents: Self.agents, rows: pending.filter { kinds.contains($0.action.kind) },
            starts: pending.filter { $0.action.kind == .watchmanStart }))
    }

    // MARK: - The phone

    func snapshot(
        heartbeatAge: TimeInterval = 10,
        watchmanStart: String? = "on",
        permissions: Bool = true,
        typing: Bool = true,
        starts: Bool = true
    ) throws -> WorkbenchReplicaSnapshot {
        var snapshot = try demoSnapshot(now: clock.now)
        snapshot.targets.removeAll { targetsGone.contains($0.id) }
        snapshot.targets = try snapshot.targets.map { target in
            guard targetsArchived.contains(target.id) else { return target }
            return try mirror(WorkbenchTarget.self, DemoSeed.JSON.target(target.id, workbench: target.workbenchID, ["archived": true]))
        }
        try editSessions(&snapshot.sessions)
        snapshot.pending = try store.pendingActions()
        snapshot.watchmanSessions = Array(records.values)
        let at = clock.now.addingTimeInterval(-heartbeatAge)
        snapshot.heartbeat = HeartbeatPayload(
            updatedAt: at, appVersion: "1.0", hubID: "hub", macName: "Acme Mac", flavor: .default, lastPublishAt: at,
            lastRelayAt: at, relayBacklog: 0, accounts: [], enabledAt: at, ownerUser: "_user", sharing: .none,
            capabilities: watchmanStart.map { HeartbeatCapabilities(watchmanStart: $0) })
        snapshot.grants = [DeviceGrant(
            deviceID: TestPhone.deviceID(), hubID: "hub", name: "Demo iPhone", scope: .private, linked: true,
            typingAllowed: typing, startSessionsAllowed: starts, permissionsAllowed: permissions)]
        return snapshot
    }

    func progress(_ subject: StartSubject = target, heartbeatAge: TimeInterval = 10) throws -> WatchmanStartProgress? {
        WatchmanStartProgress.of(
            subject, attempt: starter.watchmanAttempts[subject], snapshot: try snapshot(heartbeatAge: heartbeatAge),
            now: clock.now)
    }

    /// The start sheet of `subject` comes on the screen, and goes from it.
    func openSheet(_ subject: StartSubject = target) {
        let id = sheets[subject] ?? UUID()
        sheets[subject] = id
        starter.sheet(id, shows: subject)
    }

    /// `tab`: the host the sheet sat on, which its open hand-over leaves with it.
    func closeSheet(_ subject: StartSubject = target, on tab: AppTab = .workbench) {
        guard let id = sheets.removeValue(forKey: subject) else { return }
        starter.sheetClosed(id, on: tab)
    }

    /// The start sent from its sheet, which stays open, with its row.
    @discardableResult
    func start(_ subject: StartSubject = target, params: WatchmanStartParams = params) async throws -> PendingAction {
        openSheet(subject)
        await starter.startWatchman(subject, params: params)
        XCTAssertNil(starter.watchmanSendError)
        let id = try XCTUnwrap(starter.watchmanAttempts[subject]?.actionID)
        try refresh()
        return try XCTUnwrap(try rows().first { $0.id == id })
    }

    /// Retry and Dismiss in Not delivered, as `HubSession` does them.
    func retry(_ row: PendingAction) async throws {
        try await starter.retryUndelivered(row.id) { [outbox] in try await outbox.retry(id: row.id) }
        try refresh()
    }

    func dismiss(_ row: PendingAction) throws {
        XCTAssertTrue(try starter.dismissing { try store.dismissUndelivered(id: row.id) })
        try refresh()
    }

    /// A session's record, by id.
    struct Session {
        var id: Int64 = WatchmanStartHub.sessionID
        var target: Int64?
        var workbench = DemoSeed.acmeID
    }

    /// The board in the replica, `gone` left out. Once per hub: a second fetch starts at another cursor.
    func hydrateBoard(gone: Set<Int64> = [], archived: Set<Int64> = [], sessions: [Session] = []) async throws {
        (targetsGone, targetsArchived) = (gone, archived)
        let transport = InMemoryCloudTransport()
        var records = try DemoSeed.workbenchSlices(now: clock.now).compactMap { kind, json -> CloudRecord? in
            guard let id = json["id"] as? Int64, kind == .workbench || kind == .workbenchTarget else { return nil }
            if kind == .workbenchTarget, gone.contains(id) { return nil }
            var json = json
            if kind == .workbenchTarget, archived.contains(id) { json["archived"] = true }
            return try DemoSeed.record(kind: kind, id: id, json: json, modifiedAt: clock.now)
        }
        for session in sessions {
            var json = DemoSeed.JSON.session(session.id, workbench: session.workbench, [:])
            json["target_id"] = session.target
            records.append(try DemoSeed.record(kind: .terminalSession, id: session.id, json: json, modifiedAt: clock.now))
        }
        try await TestPhone.hub(over: transport).save(records)
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()
    }
}
