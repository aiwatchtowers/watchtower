import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Starting and stopping a session from the phone (spec §5.2, §6.5, §13 B6):
/// the start sheet's fields and defaults, the grant, an existing session's
/// Open it / Start a new one, the progress stages that follow the Mac's
/// echoes, a refusal's Try again, and Stop in the session's actions menu,
/// over the demo board and a real outbox.
@MainActor
final class StartSheetWiringTests: XCTestCase {
    private let now = Date()

    private struct Fixture {
        let store: ReplicaStore
        let outbox: ActionOutbox
        let starter: SessionStarter
        let answerer: AskAnswerer
    }

    /// The app's wiring: `HubSession.appliedObserver` hands the
    /// outbox's applied echoes to the starter and the ask answerer.
    private func makeFixture(clock: @escaping () -> Date = { Date() }) async throws -> Fixture {
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let starter = SessionStarter.sending(through: outbox, store: store, now: clock) { _, _ in }
        let answerer = AskAnswerer.sending(through: outbox, store: store, drafts: AskDraftStore())
        await outbox.setAppliedObserver(HubSession.appliedObserver(askAnswerer: answerer, sessionStarts: starter))
        return Fixture(store: store, outbox: outbox, starter: starter, answerer: answerer)
    }

    /// The demo snapshot with the store's overlay rows and a heartbeat of
    /// the given age.
    private func snapshot(
        _ store: ReplicaStore, heartbeatAge: TimeInterval = 10, grant: DeviceGrant? = nil
    ) throws -> WorkbenchReplicaSnapshot {
        var snapshot = try demoSnapshot(now: now)
        snapshot.pending = try store.pendingActions()
        let at = now.addingTimeInterval(-heartbeatAge)
        snapshot.heartbeat = HeartbeatPayload(
            updatedAt: at, appVersion: "1.0", hubID: "hub", macName: "Acme Mac", flavor: .default,
            lastPublishAt: at, lastRelayAt: at, relayBacklog: 0, accounts: [],
            enabledAt: at, ownerUser: "_user", sharing: .none
        )
        snapshot.grants = grant.map { [$0] } ?? []
        return snapshot
    }

    private func grant(typing: Bool, start: Bool) -> DeviceGrant {
        DeviceGrant(
            deviceID: DemoSeed.device.deviceID, hubID: "hub", name: "Demo iPhone", scope: .private, linked: true,
            typingAllowed: typing, startSessionsAllowed: start
        )
    }

    private func form(
        _ targetID: Int64?, _ snapshot: WorkbenchReplicaSnapshot, _ starter: SessionStarter? = nil
    ) throws -> StartSessionFormModel {
        try XCTUnwrap(StartSessionFormModel(
            workbenchID: DemoSeed.acmeID,
            targetID: targetID,
            snapshot: snapshot,
            grant: snapshot.grant(for: DemoSeed.device.deviceID),
            attempt: targetID.flatMap { starter?.attempts[$0] },
            inFlight: starter?.inFlight ?? [],
            now: now
        ))
    }

    private func target(_ id: Int64) throws -> WorkbenchTarget {
        try XCTUnwrap(try demoSnapshot(now: now).targets.first { $0.id == id })
    }

    private func startParams(_ targetID: Int64, mode: SessionStartParams.Mode = .new) throws -> SessionStartParams {
        StartSessionDraft(target: try target(targetID)).params(workbenchID: DemoSeed.acmeID, mode: mode, grant: StartGrant(nil))
    }

    /// Rewrites the only overlay row's echo.
    private func echo(
        _ fixture: Fixture,
        _ status: ActionStatus,
        reason: ActionReason? = nil,
        result: [String: JSONValue]? = nil,
        message: String? = nil
    ) async throws {
        var echo = try XCTUnwrap(fixture.store.pendingActions().first).action
        echo.status = status
        echo.reason = reason
        echo.result = result
        echo.errorMessage = message
        try await fixture.outbox.applyEcho(echo)
    }

    private func session(_ id: Int64, target: Int64, _ overrides: [String: Any]) throws -> TerminalSessionState {
        try mirror(TerminalSessionState.self, sessionJSON(id, target: target, overrides))
    }

    private func sessionJSON(_ id: Int64, target: Int64, _ overrides: [String: Any]) -> [String: Any] {
        var json = DemoSeed.JSON.session(id, workbench: DemoSeed.acmeID, overrides)
        json["target_id"] = target
        return json
    }

    /// Lands `records` in the store, as a hydrate does. Once per store: a
    /// second call's fresh transport restarts the change cursor, so its
    /// records may not land (use one transport for several hydrates).
    private func hydrate(_ store: ReplicaStore, _ records: [CloudRecord]) async throws {
        let transport = InMemoryCloudTransport()
        let hub = TestPhone.hub(over: transport)
        try await hub.save(records)
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()
    }

    // MARK: - Progress

    /// Spec §13 B6 (j): with a stale heartbeat no echo arrives, so the sheet
    /// stays on "Sent to your Mac" and says it waits for the Mac.
    func testAStaleHeartbeatKeepsTheSheetOnSentToYourMac() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.start(targetID: 400, params: try startParams(400))

        let stale = try XCTUnwrap(try form(400, try snapshot(fixture.store, heartbeatAge: 3_600), fixture.starter).progress)
        XCTAssertEqual(stale.stage, .sent)
        XCTAssertEqual(stale.current, "Sent to your tower")
        XCTAssertEqual(stale.waitingLine, "Waiting for your tower")
        XCTAssertEqual(stale.steps.map(\.state), [.current, .todo])
        XCTAssertNil(stale.openSessionID)

        let fresh = try XCTUnwrap(try form(400, try snapshot(fixture.store), fixture.starter).progress)
        XCTAssertEqual(fresh.current, "Sent to your tower")
        XCTAssertNil(fresh.waitingLine, "an online Mac gets no waiting line")
    }

    /// The stages follow the echoes: received → picked up, applied with a
    /// session id → starting, the record live with a reported state → Open
    /// session. Picked up and starting are one step, "Starting <agent>":
    /// applied and the live record arrive together, so a step of its own
    /// between them never shows (#2724).
    func testTheStagesFollowTheMacsEchoes() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.start(targetID: 400, params: try startParams(400))

        try await echo(fixture, .received)
        let picked = try XCTUnwrap(try form(400, try snapshot(fixture.store), fixture.starter).progress)
        XCTAssertEqual(picked.stage, .pickedUp)
        XCTAssertEqual(picked.current, "Starting Claude Code", "the tower took it: the launch step is the one in progress")
        XCTAssertEqual(picked.steps.map(\.title), ["Sent to your tower", "Starting Claude Code"])
        XCTAssertEqual(picked.steps.map(\.state), [.done, .current])

        // The hub's 30 s deadline answers a start still running `held` with no reason (#2572): it stays on Starting.
        try await echo(fixture, .held)
        let held = try XCTUnwrap(try form(400, try snapshot(fixture.store), fixture.starter).progress)
        XCTAssertEqual(held.current, "Starting Claude Code")
        XCTAssertEqual(held.steps.map(\.state), [.done, .current])

        try await echo(fixture, .applied, result: ["session_id": .integer(90), "stage": .string("starting")])
        try await poll({ fixture.starter.attempts[400]?.applied == true }, "the applied observer reached the starter")
        var replica = try snapshot(fixture.store)
        XCTAssertTrue(replica.pending.isEmpty, "applied removed the row")
        XCTAssertEqual(try form(400, replica, fixture.starter).progress?.stage, .starting(sessionID: 90))
        XCTAssertEqual(try form(400, replica, fixture.starter).progress?.current, "Starting Claude Code")
        XCTAssertEqual(try form(400, replica, fixture.starter).progress?.steps.map(\.state), [.done, .current])

        replica.sessions.append(try session(90, target: 400, ["state_kind": "not_started", "live": true]))
        XCTAssertEqual(try form(400, replica, fixture.starter).progress?.stage, .starting(sessionID: 90), "not_started is not open yet")

        replica.sessions[replica.sessions.count - 1] = try session(90, target: 400, ["state_kind": "running", "live": true])
        let open = try XCTUnwrap(try form(400, replica, fixture.starter).progress)
        XCTAssertEqual(open.stage, .open(sessionID: 90))
        XCTAssertEqual(open.openSessionID, 90)
        XCTAssertEqual(open.current, "Open session")
        XCTAssertEqual(open.steps.map(\.state), [.done, .done])

        // Open session ends the start: the target's sheet starts fresh.
        try fixture.starter.clear(targetID: 400)
        XCTAssertNil(try form(400, replica, fixture.starter).progress)
    }

    /// Review Important 1: a start is over once its session no longer runs.
    /// Applied → running (open) → stopped is `ended`, never `starting`
    /// again, and the sheet offers a new start once the owner is done.
    func testAStoppedSessionEndsTheStartAndTheSheetOffersANewOne() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.start(targetID: 400, params: try startParams(400))
        try await echo(fixture, .applied, result: ["session_id": .integer(90), "stage": .string("starting")])
        try await poll({ fixture.starter.attempts[400]?.applied == true }, "the applied observer reached the starter")

        var replica = try snapshot(fixture.store, grant: grant(typing: true, start: true))
        replica.sessions.append(try session(90, target: 400, ["state_kind": "running", "live": true]))
        XCTAssertEqual(try form(400, replica, fixture.starter).progress?.stage, .open(sessionID: 90))

        replica.sessions[replica.sessions.count - 1] = try session(90, target: 400, [
            "state_kind": "stopped", "state_caption": "Stopped", "state_tone": "secondary", "live": false, "is_ring": true
        ])
        let ended = try XCTUnwrap(try form(400, replica, fixture.starter).progress)
        XCTAssertEqual(ended.stage, .ended(sessionID: 90))
        XCTAssertTrue(ended.isEnded)
        XCTAssertEqual(ended.current, "The session ended")
        XCTAssertEqual(ended.caption, "The session ended", "the target's line no longer says Starting")
        XCTAssertNil(ended.openSessionID)
        XCTAssertTrue(try form(400, replica, fixture.starter).canStartAnother, "Start a new one can send")

        // Dismiss (or Start a new one) clears it: the form is back, with the
        // ended session as the target's existing one.
        try fixture.starter.clear(targetID: 400)
        let fresh = try form(400, replica, fixture.starter)
        XCTAssertNil(fresh.progress)
        XCTAssertEqual(fresh.existing?.id, 90)
        XCTAssertEqual(fresh.openIt, .resume)
        XCTAssertTrue(fresh.canStart)
    }

    /// A new session whose record arrives already not live (it exited
    /// early) ends the start too. A resumed session's record that still
    /// reads stopped from before the start stays `starting`.
    func testARecordThatArrivesNotLiveEndsANewStartOnly() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.start(targetID: 400, params: try startParams(400))
        try await echo(fixture, .applied, result: ["session_id": .integer(92), "stage": .string("starting")])
        try await poll({ fixture.starter.attempts[400]?.applied == true }, "the applied observer reached the starter")
        var replica = try snapshot(fixture.store)
        replica.sessions.append(try session(92, target: 400, ["state_kind": "stopped", "live": false, "is_ring": true]))
        XCTAssertEqual(try form(400, replica, fixture.starter).progress?.stage, .ended(sessionID: 92))

        try await hydrate(fixture.store, try DemoSeed.workbenchRecords(now: now))
        try await fixture.starter.start(targetID: 416, params: try startParams(416, mode: .openExisting))
        var resume = try XCTUnwrap(fixture.store.pendingActions().first { $0.entityRecordName == "workbench_target-416" }).action
        resume.status = .applied
        resume.result = ["session_id": .integer(16), "stage": .string("starting")]
        try await fixture.outbox.applyEcho(resume)
        try await poll({ fixture.starter.attempts[416]?.applied == true }, "the applied observer reached the starter")
        replica = try snapshot(fixture.store)
        XCTAssertEqual(
            try form(416, replica, fixture.starter).progress?.stage, .starting(sessionID: 16),
            "#16 last ran hours before the resume: its record is stale, not the end"
        )
    }

    /// Final-review iii-M4: a resumed start's end is read off the Mac's own
    /// state fields against the record the phone held when it sent the
    /// start, Mac clock against Mac clock, never against the phone's clock.
    /// Here the Mac's clock runs ten minutes ahead of the phone's.
    func testAResumedStartEndsOnANewerMacStateThanTheOneItWasSentOver() async throws {
        let fixture = try await makeFixture()
        let ahead = now.addingTimeInterval(600)
        let staleJSON = stoppedSessionJSON(16, at: ahead)
        try await hydrate(fixture.store, [try DemoSeed.record(kind: .terminalSession, id: 16, json: staleJSON, modifiedAt: now)])
        try await fixture.starter.start(targetID: 416, params: try startParams(416, mode: .openExisting))
        try await echo(fixture, .applied, result: ["session_id": .integer(16), "stage": .string("starting")])
        try await poll({ fixture.starter.attempts[416]?.applied == true }, "the applied observer reached the starter")

        var replica = try snapshot(fixture.store)
        replica.sessions.removeAll { $0.id == 16 }
        replica.sessions.append(try mirror(TerminalSessionState.self, staleJSON))
        XCTAssertEqual(
            try form(416, replica, fixture.starter).progress?.stage, .starting(sessionID: 16),
            "the record from before the resume is not its end, though the tower stamped it after the phone sent"
        )

        replica.sessions[replica.sessions.count - 1] = try mirror(
            TerminalSessionState.self, stoppedSessionJSON(16, at: ahead.addingTimeInterval(60), caption: "Exited")
        )
        XCTAssertEqual(try form(416, replica, fixture.starter).progress?.stage, .ended(sessionID: 16))
    }

    /// Final-review I1: a resumed session that goes live and exits before
    /// the phone's next cycle lands its exited record in the same hydrate
    /// that precedes the applied echo. The baseline is the record held when
    /// the start was SENT, so the start still ends. The Mac's clock runs
    /// behind the phone's here.
    func testAResumedSessionThatExitsBeforeTheEchoIsRoutedEndsTheStart() async throws {
        let fixture = try await makeFixture()
        let behind = now.addingTimeInterval(-1_200)
        // One transport for both hydrates: its change cursor carries over.
        let transport = InMemoryCloudTransport()
        let hub = TestPhone.hub(over: transport)
        let hydrator = ReplicaHydrator(transport: transport, store: fixture.store)
        try await hub.save([try DemoSeed.record(
            kind: .terminalSession, id: 16, json: stoppedSessionJSON(16, at: behind), modifiedAt: now
        )])
        _ = try await hydrator.hydrateOnce()
        try await fixture.starter.start(targetID: 416, params: try startParams(416, mode: .openExisting))
        let exitedJSON = stoppedSessionJSON(16, at: behind.addingTimeInterval(30), caption: "Exited")
        try await hub.save([try DemoSeed.record(
            kind: .terminalSession, id: 16, json: exitedJSON, modifiedAt: now.addingTimeInterval(1)
        )])
        _ = try await hydrator.hydrateOnce()
        let held = try await fixture.store.reader.read { db in
            try fixture.store.payload(forRecordName: SessionStarter.sessionRecordName(16), from: db)
        }
        XCTAssertEqual(try TerminalSessionState.decode(payload: try XCTUnwrap(held)).stateCaption, "Exited",
                       "the exited record is in the replica before the echo is routed")
        try await echo(fixture, .applied, result: ["session_id": .integer(16), "stage": .string("starting")])
        try await poll({ fixture.starter.attempts[416]?.applied == true }, "the applied observer reached the starter")

        var replica = try snapshot(fixture.store)
        replica.sessions.removeAll { $0.id == 16 }
        replica.sessions.append(try mirror(TerminalSessionState.self, exitedJSON))
        XCTAssertEqual(try form(416, replica, fixture.starter).progress?.stage, .ended(sessionID: 16))
    }

    /// Final-review I1: the old stopped record changing in a field that is
    /// not its state (an ask count, the report counts) does not end the
    /// start.
    func testANonStateChangeOnTheOldStoppedRecordDoesNotEndTheStart() async throws {
        let fixture = try await makeFixture()
        let stamp = now.addingTimeInterval(-1_200)
        try await hydrate(fixture.store, [try DemoSeed.record(
            kind: .terminalSession, id: 16, json: stoppedSessionJSON(16, at: stamp), modifiedAt: now
        )])
        try await fixture.starter.start(targetID: 416, params: try startParams(416, mode: .openExisting))
        try await echo(fixture, .applied, result: ["session_id": .integer(16), "stage": .string("starting")])
        try await poll({ fixture.starter.attempts[416]?.applied == true }, "the applied observer reached the starter")

        var replica = try snapshot(fixture.store)
        replica.sessions.removeAll { $0.id == 16 }
        var changed = stoppedSessionJSON(16, at: stamp)
        changed["open_asks"] = 1
        changed["closed_asks"] = 4
        replica.sessions.append(try mirror(TerminalSessionState.self, changed))
        XCTAssertEqual(try form(416, replica, fixture.starter).progress?.stage, .starting(sessionID: 16))
    }

    /// Session #16 of target 416, stopped, its state stamped `at` by the
    /// Mac's clock.
    private func stoppedSessionJSON(_ id: Int64, at: Date, caption: String = "Stopped") -> [String: Any] {
        sessionJSON(id, target: 416, [
            "state_kind": "stopped", "state_caption": caption, "live": false, "is_ring": true,
            "last_active_at": DemoSeed.JSON.stamp(at), "state_at": DemoSeed.JSON.stamp(at)
        ])
    }

    /// Review Minor 1: the app's one applied observer feeds both consumers.
    func testTheAppsAppliedObserverReachesTheAnswererAndTheStarter() async throws {
        let fixture = try await makeFixture()
        try await fixture.outbox.enqueue(kind: .askAnswer, entityRecordName: "owner_ask-109")
        try await fixture.starter.start(targetID: 400, params: try startParams(400))
        for var action in try fixture.store.pendingActions().map(\.action) {
            action.status = .applied
            action.result = action.kind == .askAnswer
                ? ["delivery": .string("submitted")]
                : ["session_id": .integer(93), "stage": .string("starting")]
            try await fixture.outbox.applyEcho(action)
        }
        try await poll({
            fixture.answerer.applied[109] != nil && fixture.starter.attempts[400]?.applied == true
        }, "both consumers saw their echo")
        XCTAssertEqual(fixture.answerer.applied[109], AppliedAnswer(delivery: .submitted))
        XCTAssertEqual(fixture.starter.attempts[400]?.sessionID, 93)
    }

    /// The progress lives in the app-owned starter: a sheet built again
    /// (left and reopened) shows the same stage; after a relaunch the
    /// overlay row still gives it, and an applied echo of a start sent
    /// before the relaunch is followed.
    func testTheProgressSurvivesLeavingTheSheetAndARelaunch() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.start(targetID: 400, params: try startParams(400))
        try await echo(fixture, .received)
        XCTAssertEqual(try form(400, try snapshot(fixture.store), fixture.starter).progress?.stage, .pickedUp)
        XCTAssertEqual(try form(400, try snapshot(fixture.store), fixture.starter).progress?.stage, .pickedUp)

        let relaunched = SessionStarter.sending(through: fixture.outbox, store: fixture.store) { _, _ in }
        XCTAssertEqual(try form(400, try snapshot(fixture.store), relaunched).progress?.stage, .pickedUp)

        let applied = try XCTUnwrap(fixture.store.pendingActions().first).action
        var echo = applied
        echo.status = .applied
        echo.result = ["session_id": .integer(91), "stage": .string("starting")]
        relaunched.receiveApplied(echo)
        XCTAssertEqual(relaunched.attempts[400]?.sessionID, 91)
        XCTAssertEqual(relaunched.attempts[400]?.actionID, applied.id)
    }

    // MARK: - Existing session

    /// Ruling 4: a target with a session offers Open it or Start a new one.
    /// Open it on a live session opens it on the phone and sends nothing;
    /// on one that does not run it resumes it on the Mac (`open_existing`).
    func testATargetWithASessionOffersOpenItOrStartANewOne() async throws {
        let fixture = try await makeFixture()
        let replica = try snapshot(fixture.store)

        let live = try form(415, replica)
        XCTAssertEqual(live.existing?.id, 11)
        XCTAssertEqual(live.existing?.isLive, true)
        XCTAssertEqual(live.openIt, .show(sessionID: 11))

        let withBoth = try form(421, replica)
        XCTAssertEqual(withBoth.existing?.id, 12, "a live session first, over the stopped #15")

        let stopped = try form(416, replica)
        XCTAssertEqual(stopped.existing?.id, 16)
        XCTAssertEqual(stopped.existing?.isLive, false)
        XCTAssertEqual(stopped.openIt, .resume)

        let none = try form(400, replica)
        XCTAssertNil(none.existing)
        XCTAssertNil(none.openIt)
        XCTAssertTrue(try fixture.store.pendingActions().isEmpty, "building the sheet sends nothing")

        try await fixture.starter.start(targetID: 416, params: try startParams(416, mode: .openExisting))
        let row = try XCTUnwrap(fixture.store.pendingActions().first)
        XCTAssertEqual(row.action.kind, .sessionStart)
        XCTAssertEqual(row.entityRecordName, "workbench_target-416")
        XCTAssertEqual(row.action.entityID, "416")
        XCTAssertEqual(try SessionStartParams(wireParams: row.action.params).mode, .openExisting)

        try await fixture.starter.start(targetID: 415, params: try startParams(415, mode: .new))
        let new = try XCTUnwrap(fixture.store.pendingActions().last)
        XCTAssertEqual(try SessionStartParams(wireParams: new.action.params).mode, .new, "Start a new one")
    }

    // MARK: - Fields, defaults and the grant

    /// Board #399, D6: the phone has no picker, the sheet names the Mac's
    /// default agent; a hub older than Codex support sends none (Claude Code).
    func testTheSheetNamesTheMacsDefaultAgent() async throws {
        let fixture = try await makeFixture()
        var replica = try snapshot(fixture.store)
        XCTAssertEqual(try form(415, replica).agent, "Claude Code", "no default_agent: an older hub")
        replica.workbenches = try replica.workbenches.map { workbench in
            guard workbench.id == DemoSeed.acmeID else { return workbench }
            return try mirror(Workbench.self, DemoSeed.JSON.workbench(workbench.id, ["default_agent": "codex_cli"]))
        }
        XCTAssertEqual(try form(415, replica).agent, "Codex")
        XCTAssertEqual(
            StartProgressModel(stage: .starting(sessionID: 1), macOnline: true, agentName: "Codex").current, "Starting Codex"
        )
        replica.workbenches = try replica.workbenches.map { workbench in
            guard workbench.id == DemoSeed.acmeID else { return workbench }
            return try mirror(Workbench.self, DemoSeed.JSON.workbench(workbench.id, ["default_agent": "claude_code"]))
        }
        XCTAssertEqual(try form(415, replica).agent, "Claude Code")
    }

    /// Ruling 7 and the pinned wire: Bring forward off, Plan first on, the
    /// agent Claude Code, the brief from the work-on prompt; snake_case keys.
    func testTheDefaultsGoOnTheWireWithoutABrief() async throws {
        let fixture = try await makeFixture()
        let model = try form(415, try snapshot(fixture.store))
        XCTAssertEqual(model.agent, "Claude Code")
        XCTAssertEqual(model.workbenchName, "Acme")
        XCTAssertEqual(model.targetLabel, "#415 Archive Closed Targets Now")

        let draft = StartSessionDraft(target: try target(415))
        XCTAssertEqual(draft.brief, "Work on target #415.", "prefilled from work_on_prompt")
        XCTAssertFalse(draft.bringForward)
        XCTAssertTrue(draft.planFirst)

        try await fixture.starter.start(targetID: 415, params: draft.params(workbenchID: DemoSeed.acmeID, mode: .new, grant: model.grant))
        let wire = try XCTUnwrap(fixture.store.pendingActions().first).action.params
        XCTAssertEqual(wire, [
            "workbench_id": .integer(DemoSeed.acmeID), "mode": .string("new"),
            "plan_first": .bool(true), "bring_forward": .bool(false), "early": .bool(true)
        ])
    }

    /// The brief is editable and sent only from a phone allowed to type,
    /// and only when edited; without a grant record the spec's defaults
    /// hold (typing off, starts off: the Mac allows starts, #565).
    func testTheBriefFollowsTheTypingGrant() throws {
        let store = try TestPhone.replica()
        let defaults = try form(415, try snapshot(store))
        XCTAssertEqual(defaults.grant, StartGrant(nil))
        XCTAssertFalse(defaults.grant.typingAllowed)
        XCTAssertEqual(defaults.briefCaption, "The tower uses this brief. To edit it here, allow typing for this phone on the tower.")
        XCTAssertFalse(defaults.canStart, "no grant record: the tower has not allowed starts")
        XCTAssertEqual(defaults.startCaption, SessionStartText.notAllowed(.mac))

        var draft = StartSessionDraft(target: try target(415))
        draft.brief = "Fix the archive menu first."
        XCTAssertNil(draft.params(workbenchID: DemoSeed.acmeID, mode: .new, grant: defaults.grant).brief, "typing off sends no brief")

        let typing = try form(415, try snapshot(store, grant: grant(typing: true, start: true)))
        XCTAssertEqual(typing.briefCaption, SessionStartText.briefReady, "Start needs no typing")
        XCTAssertEqual(draft.params(workbenchID: DemoSeed.acmeID, mode: .new, grant: typing.grant).brief, "Fix the archive menu first.")
        let unedited = StartSessionDraft(target: try target(415))
        XCTAssertNil(unedited.params(workbenchID: DemoSeed.acmeID, mode: .new, grant: typing.grant).brief, "an unedited prompt is the tower's own")
        var blank = unedited
        blank.brief = "  \n"
        XCTAssertNil(blank.params(workbenchID: DemoSeed.acmeID, mode: .new, grant: typing.grant).brief)
    }

    /// Review Minor 2: a clipped work-on prompt says so when the brief is
    /// editable, since an edit replaces the Mac's full prompt.
    func testAClippedPromptSaysAnEditReplacesTheMacsPrompt() throws {
        var replica = try snapshot(try TestPhone.replica(), grant: grant(typing: true, start: true))
        replica.targets.append(try mirror(WorkbenchTarget.self, DemoSeed.JSON.target(480, workbench: DemoSeed.acmeID, [
            "work_on_prompt": "Work on target #480 with a long brief…", "work_on_prompt_clipped": true
        ])))
        XCTAssertEqual(
            try form(480, replica).briefCaption,
            "The brief is shortened on the phone. Editing it replaces the tower's full prompt."
        )
        XCTAssertEqual(try form(415, replica).briefCaption, SessionStartText.briefReady, "an unclipped prompt says Start is ready")
        replica.grants = []
        XCTAssertEqual(
            try form(480, replica).briefCaption,
            "The tower uses this brief. To edit it here, allow typing for this phone on the tower."
        )
    }

    /// A phone the Mac does not allow to start sessions gets Start off with
    /// the reason (the hub would refuse `device_not_allowed`).
    func testAPhoneNotAllowedToStartCannotStart() throws {
        let model = try form(400, try snapshot(try TestPhone.replica(), grant: grant(typing: false, start: false)))
        XCTAssertFalse(model.canStart)
        XCTAssertEqual(model.startCaption, SessionStartText.notAllowed(.mac))
    }

    /// #2574: a grant record that did not read leaves Start off, but says the permissions could not be read instead
    /// of sending the owner to allow what may already be allowed.
    func testAnUnreadableGrantSaysSoInsteadOfNotAllowed() throws {
        var unreadable = try snapshot(try TestPhone.replica(), grant: nil)
        unreadable.grantProblem = .unreadable
        let model = try form(400, unreadable)
        XCTAssertFalse(model.canStart)
        XCTAssertEqual(model.startCaption, "Couldn't read this phone's permissions from Acme Mac.", "names the hub")
        XCTAssertEqual(
            WorkbenchAutomationsModel(workbenchID: DemoSeed.acmeID, snapshot: unreadable, grant: nil, inFlight: [], now: now).notAllowed,
            "Couldn't read this phone's permissions from Acme Mac."
        )
        unreadable.grantProblem = .newerFormat
        XCTAssertEqual(try form(400, unreadable).startCaption, SettingsViewModel.newerFormatNotice)
        unreadable.grantProblem = nil
        XCTAssertEqual(try form(400, unreadable).startCaption, SessionStartText.notAllowed(.mac), "no record yet: not allowed")
    }

    /// Bug 5 (design pass spec §3): with no target and a refused grant, the
    /// grant caption wins; a picked target on an allowed phone has none.
    func testTheGrantCaptionWinsOverTheMissingTarget() throws {
        let refused = try form(nil, try snapshot(try TestPhone.replica(), grant: grant(typing: false, start: false)))
        XCTAssertFalse(refused.canStart)
        XCTAssertEqual(refused.startCaption, SessionStartText.notAllowed(.mac))
        XCTAssertNil(try form(415, try snapshot(try TestPhone.replica(), grant: grant(typing: true, start: true))).startCaption)
    }

    /// #565: the Mac's hint says where the owner allows starts, and the
    /// phone's own toggle off says so first.
    func testTheStartCaptionSaysWhereToAllowIt() throws {
        let replica = try snapshot(try TestPhone.replica(), grant: grant(typing: true, start: false))
        XCTAssertEqual(
            try form(415, replica).startCaption,
            "Your Mac has not allowed this phone to start sessions. "
                + "On the Mac: Watchtower → Settings → Mobile → allow typing, then starting sessions."
        )
        let turnedOff = try XCTUnwrap(StartSessionFormModel(
            workbenchID: DemoSeed.acmeID, targetID: 415, snapshot: replica,
            grant: replica.grant(for: DemoSeed.device.deviceID), attempt: nil, inFlight: [], now: now,
            startsTurnedOn: false
        ))
        XCTAssertFalse(turnedOff.canStart)
        XCTAssertEqual(turnedOff.startCaption, "Start sessions from this phone is off in Settings.")
        let allowed = try snapshot(try TestPhone.replica(), grant: grant(typing: true, start: true))
        XCTAssertTrue(try form(415, allowed).canStart)
    }

    /// #565: a newer hub's `start_sessions_granted` decides even when the
    /// phone's own toggle (`start_sessions_allowed`) is on; Settings shows
    /// the Mac's answer under the toggle.
    func testTheMacsStartGrantDecidesOverThePhonesToggle() throws {
        let refused = DeviceGrant(
            deviceID: DemoSeed.device.deviceID, hubID: "hub", name: "Demo iPhone", scope: .private, linked: true,
            typingAllowed: true, startSessionsAllowed: true, mayStartSessions: false
        )
        let model = try form(415, try snapshot(try TestPhone.replica(), grant: refused))
        XCTAssertFalse(model.canStart)
        XCTAssertEqual(model.startCaption, SessionStartText.notAllowed(.mac))
        XCTAssertEqual(
            SettingsView.startSessionsCaption(grant: refused, host: .mac),
            "Allow it on your Mac: Watchtower → Settings → Mobile, after typing"
        )
        XCTAssertEqual(SettingsView.startSessionsCaption(grant: grant(typing: true, start: true), host: .mac), "Allowed")
    }

    /// From the Workbench header no target is set: Start waits for one, and
    /// picking one fills the brief from its work-on prompt. Archived
    /// targets are not offered.
    func testTheHeadersNewSessionPicksATarget() throws {
        let model = try form(nil, try snapshot(try TestPhone.replica(), grant: grant(typing: true, start: true)))
        XCTAssertNil(model.target)
        XCTAssertFalse(model.canStart)
        XCTAssertEqual(model.startCaption, "Choose a target to start", "Start says why it is off")
        XCTAssertNil(model.progress)
        XCTAssertTrue(model.targetOptions.contains { $0.id == 415 })
        XCTAssertFalse(model.targetOptions.contains { $0.id == 417 || $0.id == 390 }, "archived targets stay off")
        XCTAssertFalse(model.targetOptions.contains { $0.id == 500 }, "another workbench's targets stay off")

        var draft = StartSessionDraft(target: nil)
        draft.pick(try target(430))
        XCTAssertEqual(draft.targetID, 430)
        XCTAssertEqual(draft.brief, "Work on target #430.")
    }

    /// #1790: a picked target starts without typing — the brief is the Mac's
    /// prompt (not sent unedited), the caption says so, and its intent shows
    /// read-only; an empty intent shows nothing; no target shows no intent.
    func testAPickedTargetStartsWithoutTypingAndShowsItsIntent() throws {
        let replica = try snapshot(try TestPhone.replica(), grant: grant(typing: true, start: true))
        let model = try form(415, replica)
        XCTAssertTrue(model.canStart)
        XCTAssertNil(model.startCaption)
        XCTAssertEqual(model.briefCaption, "Ready to start. Edit only to add instructions.")
        XCTAssertEqual(model.targetIntent, "Archive closed targets on demand from the header menu.")
        let draft = StartSessionDraft(target: try target(415))
        XCTAssertNil(draft.params(workbenchID: DemoSeed.acmeID, mode: .new, grant: model.grant).brief)

        XCTAssertNil(try form(430, replica).targetIntent, "a target without an intent shows none")
        XCTAssertNil(try form(nil, replica).targetIntent)
        XCTAssertNil(try form(nil, replica).briefCaption, "no target, no brief caption")
    }

    // MARK: - Refusals

    /// Ruling 5: a refusal shows the hub's message and stays; only Try
    /// again sends, as a new action with the same params.
    func testARefusalShowsTheMacsMessageAndOnlyTryAgainSendsAgain() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.start(targetID: 400, params: try startParams(400))
        let firstID = try XCTUnwrap(fixture.store.pendingActions().first).id
        try await echo(fixture, .failed, reason: .claudeNotFound, message: "Claude Code was not found on the tower")

        let failed = try XCTUnwrap(try form(400, try snapshot(fixture.store), fixture.starter).progress)
        XCTAssertEqual(failed.failure, "Claude Code was not found on the tower")
        XCTAssertEqual(failed.caption, "Claude Code was not found on the tower")
        XCTAssertEqual(failed.steps.map(\.state), [.todo, .todo])
        XCTAssertEqual(try fixture.store.pendingActions().count, 1, "nothing retried on its own")

        let row = try XCTUnwrap(failed.failedRow)
        let retried = try await fixture.starter.retry(row)
        XCTAssertTrue(retried)
        let rows = try fixture.store.pendingActions()
        XCTAssertEqual(rows.count, 1, "the refused row goes once the retry is queued")
        XCTAssertNotEqual(rows.first?.id, firstID)
        XCTAssertEqual(rows.first?.action.params, row.action.params)
        XCTAssertEqual(try form(400, try snapshot(fixture.store), fixture.starter).progress?.stage, .sent)
    }

    /// A hub restart mid-start says so when the echo carries no message;
    /// Dismiss clears the start.
    func testAnUnknownOutcomeSaysTheMacRestarted() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.start(targetID: 400, params: try startParams(400))
        try await echo(fixture, .failed, reason: .outcomeUnknown)

        XCTAssertEqual(
            try form(400, try snapshot(fixture.store), fixture.starter).progress?.failure,
            "Your tower restarted while applying this — check it on the tower"
        )
        try fixture.starter.clear(targetID: 400)
        XCTAssertTrue(try fixture.store.pendingActions().isEmpty)
        XCTAssertNil(try form(400, try snapshot(fixture.store), fixture.starter).progress)
    }

    /// Ruling 8: a second start while the first is still saving sends
    /// nothing, and the sheet's Start is off meanwhile.
    func testASecondStartWhileTheFirstIsSavingSendsNothing() async throws {
        let gate = Gate()
        let sent = Counter()
        let starter = SessionStarter(
            enqueue: { _, _, _ in
                sent.count += 1
                await gate.wait()
                return "action-\(sent.count)"
            },
            remove: { _ in }, recordConfirm: { _, _ in }
        )
        let params = try startParams(400)

        let first = Task { try await starter.start(targetID: 400, params: params) }
        // Released on every path, so a failing assertion leaks no waiter.
        defer { Task { await gate.release() } }
        try await poll { sent.count == 1 }
        XCTAssertFalse(try form(400, try snapshot(try TestPhone.replica()), starter).canStart, "Start is off while saving")

        let secondDone = expectation(description: "the second start returns")
        let secondSent = Counter(-1)
        Task {
            secondSent.count = try await starter.start(targetID: 400, params: params) ? 1 : 0
            secondDone.fulfill()
        }
        await fulfillment(of: [secondDone])
        XCTAssertEqual(secondSent.count, 0, "the second start sent nothing")
        XCTAssertEqual(sent.count, 1)

        await gate.release()
        let firstSent = try await first.value
        XCTAssertTrue(firstSent)
        XCTAssertEqual(starter.attempts[400]?.actionID, "action-1")
    }

    // MARK: - No target (#1189)

    /// The header's New session opens on "No target": Start waits for a
    /// task, then sends `session_start` with no entity, the task as the
    /// brief and the toggles; the stages follow the echoes by workbench.
    func testAStartWithoutATargetSendsTheTaskAndFollowsTheEchoes() async throws {
        let fixture = try await makeFixture()
        let replica = try snapshot(fixture.store, grant: grant(typing: true, start: true))
        var draft = StartSessionDraft(target: nil, untargeted: true)
        XCTAssertTrue(draft.isUntargeted)
        XCTAssertEqual(draft.brief, "", "no work-on prompt to prefill")

        func model(_ draft: StartSessionDraft, _ snapshot: WorkbenchReplicaSnapshot) throws -> StartSessionFormModel {
            try XCTUnwrap(StartSessionFormModel(
                workbenchID: DemoSeed.acmeID, targetID: nil, untargetedTask: draft.brief, snapshot: snapshot,
                grant: snapshot.grant(for: DemoSeed.device.deviceID),
                attempt: fixture.starter.attempt(.untargeted(workbenchID: DemoSeed.acmeID)),
                inFlight: fixture.starter.inFlight, now: now
            ))
        }
        let empty = try model(draft, replica)
        XCTAssertTrue(empty.isUntargeted)
        XCTAssertFalse(empty.canStart)
        XCTAssertEqual(empty.startCaption, SessionStartText.describeTask)

        draft.brief = "   "
        XCTAssertFalse(try model(draft, replica).canStart, "whitespace is no task")
        draft.brief = "Add a dark mode toggle"
        let ready = try model(draft, replica)
        XCTAssertTrue(ready.canStart)
        XCTAssertNil(ready.startCaption)

        let params = draft.params(workbenchID: DemoSeed.acmeID, mode: .new, grant: ready.grant)
        XCTAssertEqual(params.brief, "Add a dark mode toggle")
        XCTAssertTrue(params.planFirst)
        let started = try await fixture.starter.startUntargeted(params: params)
        XCTAssertTrue(started)
        let row = try XCTUnwrap(fixture.store.pendingActions().first)
        XCTAssertEqual(row.action.kind, .sessionStart)
        XCTAssertNil(row.entityRecordName, "no target")
        XCTAssertNil(row.action.entityID)
        XCTAssertEqual(row.action.params["early"], .bool(true))

        let sent = try XCTUnwrap(try model(draft, try snapshot(fixture.store, grant: grant(typing: true, start: true))).progress)
        XCTAssertEqual(sent.stage, .sent)
        try await echo(fixture, .received)
        let picked = try XCTUnwrap(try model(draft, try snapshot(fixture.store, grant: grant(typing: true, start: true))).progress)
        XCTAssertEqual(picked.stage, .pickedUp)
        try await echo(fixture, .applied, result: ["session_id": .integer(95), "stage": .string("starting")])
        try await poll({
            fixture.starter.attempt(.untargeted(workbenchID: DemoSeed.acmeID))?.applied == true
        }, "the applied observer reached the starter")
        XCTAssertEqual(fixture.starter.attempt(.untargeted(workbenchID: DemoSeed.acmeID))?.sessionID, 95)
        XCTAssertTrue(fixture.starter.attempts.isEmpty, "no target's start")

        try fixture.starter.clear(.untargeted(workbenchID: DemoSeed.acmeID))
        XCTAssertNil(fixture.starter.attempt(.untargeted(workbenchID: DemoSeed.acmeID)))
    }

    /// #2550: Try again of a refused start gates on the grants, not on the draft's task
    /// (the task editor is hidden on that screen and the row resends its own params).
    func testTryAgainOfARefusedUntargetedStartNeedsNoDraftTask() async throws {
        let fixture = try await makeFixture()
        let sentParams = SessionStartParams(
            workbenchID: DemoSeed.acmeID, mode: .new, planFirst: true, bringForward: false, brief: "Add a dark mode toggle"
        )
        let started = try await fixture.starter.startUntargeted(params: sentParams)
        XCTAssertTrue(started)
        try await echo(fixture, .failed, reason: .expired)

        func model(typing: Bool) throws -> StartSessionFormModel {
            let replica = try snapshot(fixture.store, grant: grant(typing: typing, start: true))
            return try XCTUnwrap(StartSessionFormModel(
                workbenchID: DemoSeed.acmeID, targetID: nil, untargetedTask: "", snapshot: replica,
                grant: replica.grant(for: DemoSeed.device.deviceID),
                attempt: fixture.starter.attempt(.untargeted(workbenchID: DemoSeed.acmeID)),
                inFlight: fixture.starter.inFlight, now: now
            ))
        }
        let typing = try model(typing: true)
        XCTAssertNotNil(typing.progress?.failedRow)
        XCTAssertFalse(typing.canStart, "the empty draft cannot start a new one")
        XCTAssertTrue(typing.canRetry)
        XCTAssertFalse(try model(typing: false).canRetry, "the hub refuses an untargeted start without typing")
        let retried = try await fixture.starter.retry(try XCTUnwrap(typing.progress?.failedRow))
        XCTAssertTrue(retried, "the refused row's own params go again")
    }

    /// #2550: a refused target start retries with no typing grant while starts are on, and not on
    /// an archived target (the hub refuses it).
    func testTryAgainOfARefusedTargetStartNeedsALiveTarget() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.start(targetID: 400, params: try startParams(400))
        try await echo(fixture, .failed, reason: .claudeNotFound)
        let replica = try snapshot(fixture.store, grant: grant(typing: false, start: true))
        XCTAssertTrue(try form(400, replica, fixture.starter).canRetry)
        let off = try snapshot(fixture.store, grant: grant(typing: true, start: false))
        XCTAssertFalse(try form(400, off, fixture.starter).canRetry, "starts are off on the Mac")

        let other = try await makeFixture()
        try await other.starter.start(targetID: 417, params: try startParams(417))
        try await echo(other, .failed, reason: .claudeNotFound)
        let archivedReplica = try snapshot(other.store, grant: grant(typing: true, start: true))
        let archived = try form(417, archivedReplica, other.starter)
        XCTAssertTrue(try XCTUnwrap(archived.target).archived)
        XCTAssertNotNil(archived.progress?.failedRow)
        XCTAssertFalse(archived.canRetry, "an archived target cannot be started")
        XCTAssertFalse(archived.canStartAnother)
    }

    /// #2550: an ended untargeted start with an empty draft offers Start a new one, which only
    /// returns to the form (sends nothing); with no typing grant it is off.
    func testStartANewOneOfAnEndedUntargetedStartReturnsToTheForm() async throws {
        let fixture = try await makeFixture()
        let params = SessionStartParams(
            workbenchID: DemoSeed.acmeID, mode: .new, planFirst: true, bringForward: false, brief: "Add a dark mode toggle"
        )
        let started = try await fixture.starter.startUntargeted(params: params)
        XCTAssertTrue(started)
        try await echo(fixture, .applied, result: ["session_id": .integer(95), "stage": .string("starting")])
        let subject = StartSubject.untargeted(workbenchID: DemoSeed.acmeID)
        try await poll({ fixture.starter.attempt(subject)?.applied == true }, "the applied observer reached the starter")

        var replica = try snapshot(fixture.store, grant: grant(typing: true, start: true))
        replica.sessions.append(try session(95, target: 400, [
            "state_kind": "stopped", "state_caption": "Stopped", "state_tone": "secondary", "live": false, "is_ring": true
        ]))
        func model(_ replica: WorkbenchReplicaSnapshot) throws -> StartSessionFormModel {
            try XCTUnwrap(StartSessionFormModel(
                workbenchID: DemoSeed.acmeID, targetID: nil, untargetedTask: "", snapshot: replica,
                grant: replica.grant(for: DemoSeed.device.deviceID),
                attempt: fixture.starter.attempt(subject), inFlight: fixture.starter.inFlight, now: now
            ))
        }
        let ended = try model(replica)
        XCTAssertTrue(try XCTUnwrap(ended.progress).isEnded)
        XCTAssertFalse(ended.canStart, "the empty draft cannot start a new one")
        XCTAssertTrue(ended.canStartAnother, "the button returns to the form")
        let rows = try fixture.store.pendingActions().count
        try fixture.starter.clear(subject)
        XCTAssertNil(try model(replica).progress)
        XCTAssertEqual(try fixture.store.pendingActions().count, rows, "clearing sends nothing")

        var noTyping = replica
        noTyping.grants = [grant(typing: false, start: true)]
        XCTAssertFalse(try model(noTyping).canStartAnother)
        let typedNoTyping = try XCTUnwrap(StartSessionFormModel(
            workbenchID: DemoSeed.acmeID, targetID: nil, untargetedTask: "Add a dark mode toggle", snapshot: noTyping,
            grant: noTyping.grant(for: DemoSeed.device.deviceID),
            attempt: fixture.starter.attempt(subject), inFlight: fixture.starter.inFlight, now: now
        ))
        XCTAssertFalse(typedNoTyping.canStart, "a typed task without the typing grant is refused by the hub")
        XCTAssertFalse(typedNoTyping.canStartAnother)
    }

    /// #2550: only the start sheet names a refusal's reason; stop keeps its own wording.
    func testStopKeepsItsFallbackForAnExpiredRow() async throws {
        let fixture = try await makeFixture()
        let stopped = try await fixture.starter.stop(sessionID: 11)
        XCTAssertTrue(stopped)
        try await echo(fixture, .failed, reason: .expired)
        let replica = try snapshot(fixture.store)
        let live = try XCTUnwrap(replica.session(11))
        let model = SessionActionsModel(session: live, snapshot: replica, inFlight: [], now: now)
        XCTAssertEqual(model.stopRows.map(\.state), [.failed(SessionStartText.stopFailed)])
    }

    /// #2550: a start's refusal without a message names its reason; the hub's message wins.
    func testAStartRefusalWithoutAMessageNamesItsReason() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.start(targetID: 400, params: try startParams(400))
        func failure() throws -> String? {
            try form(400, try snapshot(fixture.store), fixture.starter).progress?.failure
        }
        try await echo(fixture, .failed, reason: .expired)
        XCTAssertEqual(try failure(), SessionStartText.startExpired)
        XCTAssertFalse(SessionStartText.startExpired.contains("24"), "the window is not the start's to name")
        for (reason, text) in [
            (ActionReason.unsupportedInPOC, SessionStartText.startUnsupported),
            (.wrongHub, SessionStartText.startWrongHub),
            (.deviceNotLinked, SessionStartText.startNotLinked),
            (.outcomeUnknown, SessionStartText.outcomeUnknown),
            (.writeFailed, SessionStartText.startFailed)
        ] {
            try await echo(fixture, .failed, reason: reason)
            XCTAssertEqual(try failure(), text, "\(reason)")
        }
        try await echo(fixture, .failed, reason: .unsupportedInPOC, message: "Update Watchtower on the tower")
        XCTAssertEqual(try failure(), "Update Watchtower on the tower")
        try await echo(fixture, .failed, reason: nil)
        XCTAssertEqual(try failure(), SessionStartText.startFailed)
    }

    /// Picking a target after "No target" fills the brief from its work-on
    /// prompt; "No target" again starts an empty task.
    func testPickingBetweenATargetAndNoTarget() throws {
        var draft = StartSessionDraft(target: nil, untargeted: true)
        draft.brief = "Something"
        draft.pick(try target(415))
        XCTAssertFalse(draft.isUntargeted)
        XCTAssertEqual(draft.targetID, 415)
        XCTAssertEqual(draft.brief, try target(415).workOnPrompt)
        draft.pickUntargeted()
        XCTAssertTrue(draft.isUntargeted)
        XCTAssertNil(draft.targetID)
        XCTAssertEqual(draft.brief, "")
        draft.clearPick()
        XCTAssertFalse(draft.isUntargeted)
        XCTAssertNil(draft.targetID)
    }

    // MARK: - Images (phone images plan Task 4)

    /// Answers each upload at once: applied, or refused while `refuses` is set.
    @MainActor
    private final class FakeUploads: WorkbenchUploading {
        var refuses = false

        func upload(_ payload: WorkbenchUploadPayload, file: URL) async -> WorkbenchUploadPayload? {
            var echo = payload
            echo.status = refuses ? .failed : .applied
            return echo
        }
    }

    private func stagedImages(_ uploads: FakeUploads? = nil) -> StagedImages {
        let staging = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: staging) }
        return StagedImages(
            workbenchID: DemoSeed.acmeID, hubID: "hub", deviceID: { DemoSeed.device.deviceID }, uploader: uploads ?? FakeUploads(),
            staging: staging
        )
    }

    private func png() throws -> Data {
        let image = UIGraphicsImageRenderer(size: CGSize(width: 4, height: 4)).image { context in
            UIColor.red.setFill()
            context.fill(CGRect(x: 0, y: 0, width: 4, height: 4))
        }
        return try XCTUnwrap(image.pngData())
    }

    /// The form as the sheet builds it from its draft and images.
    private func form(
        _ draft: StartSessionDraft, _ images: StagedImages, _ fixture: Fixture, typing: Bool = true, loadingPhotos: Bool = false
    ) throws -> StartSessionFormModel {
        let replica = try snapshot(fixture.store, grant: grant(typing: typing, start: true))
        let subject = draft.targetID.map(StartSubject.target) ?? .untargeted(workbenchID: DemoSeed.acmeID)
        return try XCTUnwrap(StartSessionFormModel(
            workbenchID: DemoSeed.acmeID, targetID: draft.targetID, untargetedTask: draft.isUntargeted ? draft.brief : nil,
            hasImages: !images.images.isEmpty, imagesUploaded: images.canSend, loadingPhotos: loadingPhotos, snapshot: replica,
            grant: replica.grant(for: DemoSeed.device.deviceID), attempt: fixture.starter.attempt(subject),
            inFlight: fixture.starter.inFlight, now: now
        ))
    }

    private func params(_ draft: StartSessionDraft, _ images: StagedImages, typing: Bool = true) -> SessionStartParams {
        draft.params(
            workbenchID: DemoSeed.acmeID, mode: .new, grant: StartGrant(grant(typing: typing, start: true)), uploadIDs: images.uploadIDs
        )
    }

    /// Start is off while a picked photo loads and while an image uploads or failed; a Retry that lands turns it on.
    func testStartWaitsForEveryUpload() async throws {
        let fixture = try await makeFixture()
        let uploads = FakeUploads()
        let images = stagedImages(uploads)
        let draft = StartSessionDraft(target: try target(400))
        XCTAssertTrue(try form(draft, images, fixture).canStart, "no images: nothing to wait for")
        XCTAssertFalse(try form(draft, images, fixture, loadingPhotos: true).canStart, "a picked photo is not staged yet")
        XCTAssertTrue(try form(draft, images, fixture, typing: false, loadingPhotos: true).canStart)

        uploads.refuses = true
        images.add(.camera(try png()))
        XCTAssertFalse(try form(draft, images, fixture).canStart, "uploading")
        await images.settled()
        XCTAssertFalse(try form(draft, images, fixture).canStart, "failed")
        XCTAssertTrue(try form(draft, images, fixture, typing: false).canStart, "images are not sent without typing")

        uploads.refuses = false
        images.retry(id: images.images[0].id)
        await images.settled()
        XCTAssertTrue(try form(draft, images, fixture).canStart)
    }

    /// The ids go with the start; the unedited brief still stays off the wire. Without images, or without the typing
    /// grant, the key is left out.
    func testStartParamsCarryUploadIds() async throws {
        let images = stagedImages()
        let draft = StartSessionDraft(target: try target(400))
        XCTAssertNil(try params(draft, images).wireParams()["upload_ids"], "no images: the wire is as before")

        images.add(.pasted([try png(), try png()]))
        await images.settled()
        XCTAssertEqual(images.uploadIDs.count, 2)
        let wire = try params(draft, images).wireParams()
        XCTAssertEqual(wire["upload_ids"], .array(images.uploadIDs.map(JSONValue.string)))
        XCTAssertEqual(wire["early"], .bool(true))
        XCTAssertNil(wire["brief"], "images do not replace the tower's work-on prompt")
        XCTAssertNil(try params(draft, images, typing: false).wireParams()["upload_ids"])
    }

    /// A start with no target may be images alone.
    func testAnUntargetedStartWithImagesNeedsNoText() async throws {
        let fixture = try await makeFixture()
        let images = stagedImages()
        let draft = StartSessionDraft(target: nil, untargeted: true)
        XCTAssertFalse(try form(draft, images, fixture).canStart)

        images.add(.camera(try png()))
        await images.settled()
        let model = try form(draft, images, fixture)
        XCTAssertTrue(model.canStart)
        XCTAssertNil(model.startCaption)
        XCTAssertFalse(try form(draft, images, fixture, typing: false).canStart)
    }

    /// A refused or unknown start keeps the brief and the images: the next Start is a new action with the same ids.
    func testUploadPendingKeepsDraftForResend() async throws {
        for reason in [ActionReason.uploadPending, .outcomeUnknown] {
            let fixture = try await makeFixture()
            let images = stagedImages()
            images.add(.camera(try png()))
            await images.settled()
            let ids = images.uploadIDs
            var draft = StartSessionDraft(target: try target(400))
            draft.brief = "Match the screenshot"

            try await fixture.starter.start(targetID: 400, params: params(draft, images))
            let first = try XCTUnwrap(fixture.store.pendingActions().first).action
            try await echo(fixture, .failed, reason: reason)
            XCTAssertEqual(images.uploadIDs, ids, "\(reason)")
            let refused = try form(draft, images, fixture)
            XCTAssertNotNil(refused.progress?.failedRow)
            XCTAssertTrue(refused.canRetry)

            // Dismiss goes back to the form; Start sends again.
            try fixture.starter.clear(.target(400))
            XCTAssertTrue(try form(draft, images, fixture).canStart)
            try await fixture.starter.start(targetID: 400, params: params(draft, images))
            let rows = try fixture.store.pendingActions()
            XCTAssertEqual(rows.count, 1)
            let second = try XCTUnwrap(rows.first).action
            XCTAssertNotEqual(second.id, first.id)
            XCTAssertEqual(second.params, first.params, "the same brief and upload ids")
        }
    }

    /// Try again on the refusal resends the row's own upload ids.
    func testTryAgainResendsTheUploadIds() async throws {
        let fixture = try await makeFixture()
        let images = stagedImages()
        images.add(.camera(try png()))
        await images.settled()
        let ids = images.uploadIDs
        let draft = StartSessionDraft(target: try target(400))
        try await fixture.starter.start(targetID: 400, params: params(draft, images))
        try await echo(fixture, .failed, reason: .uploadPending)
        let row = try XCTUnwrap(try form(draft, images, fixture).progress?.failedRow)

        // The sheet was left meanwhile: its images are gone, the row still names them.
        images.clear()
        let retried = try await fixture.starter.retry(row)
        XCTAssertTrue(retried)
        let again = try XCTUnwrap(fixture.store.pendingActions().first).action
        XCTAssertNotEqual(again.id, row.action.id)
        XCTAssertEqual(try SessionStartParams(wireParams: again.params).uploadIDs, ids)
    }

    /// The session of an applied start ended with the sheet still open: Start a new one sends the same brief and images.
    func testAStartAfterAnAppliedOneCarriesTheSameImages() async throws {
        let fixture = try await makeFixture()
        let images = stagedImages()
        images.add(.camera(try png()))
        await images.settled()
        var draft = StartSessionDraft(target: try target(400))
        draft.brief = "Match the screenshot"
        try await fixture.starter.start(targetID: 400, params: params(draft, images))
        let first = try XCTUnwrap(fixture.store.pendingActions().first).action
        try await echo(fixture, .applied, result: ["session_id": .integer(95), "stage": .string("starting")])
        try await poll({ fixture.starter.attempts[400]?.applied == true }, "the applied observer reached the starter")

        try fixture.starter.clear(.target(400))
        XCTAssertTrue(try form(draft, images, fixture).canStart)
        try await fixture.starter.start(targetID: 400, params: params(draft, images))
        let second = try XCTUnwrap(fixture.store.pendingActions().first { $0.id != first.id }).action
        XCTAssertEqual(second.params, first.params)
        XCTAssertEqual(try SessionStartParams(wireParams: second.params).uploadIDs, images.uploadIDs)
        XCTAssertEqual(images.uploadIDs.count, 1)
    }

    // MARK: - Stop

    /// Ruling 6: Stop is offered on a live session only; it sends
    /// `session_stop` with `{}` and shows in place until the Mac applies
    /// it. Finish stays hidden without typing (`SessionInputWiringTests`).
    func testStopSendsSessionStopForALiveSessionOnly() async throws {
        let fixture = try await makeFixture()
        var replica = try snapshot(fixture.store)
        let live = try XCTUnwrap(replica.session(11))
        // Stop takes the typing grant (as Interrupt), not the start grant (#2577).
        let typing = grant(typing: true, start: false)
        func model(_ session: TerminalSessionState, _ replica: WorkbenchReplicaSnapshot) -> SessionActionsModel {
            SessionActionsModel(session: session, snapshot: replica, inFlight: [], now: now, grant: typing, typingRequested: true)
        }
        let actions = model(live, replica)
        XCTAssertTrue(actions.canStop)
        XCTAssertFalse(actions.showsFinish)

        let notLive = model(try XCTUnwrap(replica.session(13)), replica)
        XCTAssertFalse(notLive.canStop)
        XCTAssertFalse(notLive.hasActions, "no menu on a session that does not run")

        let stopped = try await fixture.starter.stop(sessionID: 11)
        XCTAssertTrue(stopped)
        let row = try XCTUnwrap(fixture.store.pendingActions().first)
        XCTAssertEqual(row.action.kind, .sessionStop)
        XCTAssertEqual(row.entityRecordName, "terminal_session-11")
        XCTAssertEqual(row.action.params, [:])

        replica = try snapshot(fixture.store)
        let pending = model(live, replica)
        XCTAssertFalse(pending.canStop, "one stop at a time")
        XCTAssertEqual(pending.stopRows.map(\.state), [.sending("Stopping…")])
        let asleep = model(live, try snapshot(fixture.store, heartbeatAge: 3_600))
        XCTAssertEqual(asleep.stopRows.map(\.state), [.sending("Waiting for your tower")])

        try await echo(fixture, .failed, reason: .notFound, message: "This session no longer exists on the tower")
        let refused = model(live, try snapshot(fixture.store))
        XCTAssertEqual(refused.stopRows.map(\.state), [.failed("This session no longer exists on the tower")])
        XCTAssertTrue(refused.canStop, "a refusal does not lock Stop")
        try fixture.starter.dismiss(try XCTUnwrap(refused.stopRows.first).pending)
        XCTAssertTrue(try fixture.store.pendingActions().isEmpty)
    }

    func testTheStartScreensDrawNoOrange() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.start(targetID: 400, params: try startParams(400))
        var uses = try form(400, try snapshot(fixture.store, heartbeatAge: 3_600), fixture.starter).toneUses
        try await echo(fixture, .failed, reason: .claudeNotFound, message: "Claude Code was not found on the tower")
        uses += try form(400, try snapshot(fixture.store), fixture.starter).toneUses
        XCTAssertFalse(uses.isEmpty)
        XCTAssertFalse(uses.contains { $0.tone == .orange }, "progress stages are not orange")
    }

    // MARK: - No session record after applied (#2576)

    /// The starter stamps the applied echo with its clock: the record wait counts from there.
    func testTheAppliedEchoStampsTheAttemptWithTheStartersClock() throws {
        let appliedAt = now.addingTimeInterval(42)
        let starter = SessionStarter(enqueue: { _, _, _ in "s1" }, remove: { _ in }, now: { appliedAt }, recordConfirm: { _, _ in })
        var action = ActionRequestPayload(
            id: "s1", kind: .sessionStart, entityID: "400", params: try startParams(400).wireParams(),
            createdAt: now, deviceID: DemoSeed.device.deviceID)
        action.status = .applied
        action.result = ["session_id": .integer(7)]
        starter.receiveApplied(action)
        XCTAssertEqual(starter.attempts[400]?.appliedAt, appliedAt)
        XCTAssertEqual(starter.attempts[400]?.sessionID, 7)
    }

    /// An applied start whose session record never reaches the phone stops claiming "Starting" once
    /// `StartStage.recordWait` passed: the sheet sends the owner to the tower (not a failure), and a late record
    /// still opens the session.
    func testAnAppliedStartWithNoRecordTurnsToCheckOnTheTower() throws {
        let replica = try snapshot(try TestPhone.replica())
        XCTAssertNil(replica.session(7))
        var attempt = StartAttempt(actionID: "s1", targetID: 400, params: try startParams(400))
        attempt.applied = true
        attempt.appliedAt = now
        attempt.sessionID = 7

        let before = now.addingTimeInterval(StartStage.recordWait - 1)
        XCTAssertEqual(StartStage.of(.target(400), attempt: attempt, snapshot: replica, now: before), .starting(sessionID: 7))
        let due = now.addingTimeInterval(StartStage.recordWait)
        XCTAssertEqual(StartStage.of(.target(400), attempt: attempt, snapshot: replica, now: due), .unconfirmed(sessionID: 7))

        let progress = try XCTUnwrap(StartProgressModel.of(targetID: 400, attempt: attempt, snapshot: replica, now: due))
        XCTAssertNil(progress.failure, "not an error: the tower applied the start")
        XCTAssertNil(progress.failedRow)
        XCTAssertFalse(progress.isEnded)
        XCTAssertNil(progress.openSessionID, "no record to open yet")
        XCTAssertEqual(progress.notice, SessionStartText.checkOnTower)
        XCTAssertEqual(progress.caption, SessionStartText.checkOnTower)
        XCTAssertEqual(progress.steps.map(\.state), [.done, .waiting], "nothing shows as in progress")
        XCTAssertFalse(progress.toneUses.contains { $0.element.hasPrefix("start step Starting") })

        var late = replica
        late.sessions.append(try session(7, target: 400, ["live": true, "state_kind": "working"]))
        XCTAssertEqual(StartStage.of(.target(400), attempt: attempt, snapshot: late, now: due), .open(sessionID: 7))
    }

    /// Review #2576: a resume whose only record is the stopped one from before the start (no newer Mac state) also
    /// turns to check-on-the-tower after the wait; a newer state still ends it.
    func testAResumeWithOnlyItsOldRecordTurnsToCheckOnTheTower() throws {
        let old = try mirror(TerminalSessionState.self, stoppedSessionJSON(16, at: now.addingTimeInterval(-1_200)))
        var replica = try snapshot(try TestPhone.replica())
        replica.sessions.removeAll { $0.id == 16 }
        replica.sessions.append(old)
        var attempt = StartAttempt(actionID: "s1", targetID: 416, params: try startParams(416, mode: .openExisting))
        attempt.applied = true
        attempt.appliedAt = now
        attempt.sessionID = 16
        attempt.baseline = [16: old]

        XCTAssertEqual(
            StartStage.of(.target(416), attempt: attempt, snapshot: replica, now: now.addingTimeInterval(StartStage.recordWait - 1)),
            .starting(sessionID: 16))
        let due = now.addingTimeInterval(StartStage.recordWait)
        XCTAssertEqual(StartStage.of(.target(416), attempt: attempt, snapshot: replica, now: due), .unconfirmed(sessionID: 16))

        var exited = replica
        exited.sessions.removeAll { $0.id == 16 }
        exited.sessions.append(try mirror(TerminalSessionState.self, stoppedSessionJSON(16, at: now.addingTimeInterval(30), caption: "Exited")))
        XCTAssertEqual(StartStage.of(.target(416), attempt: attempt, snapshot: exited, now: due), .ended(sessionID: 16))
    }

    /// An applied echo without a session id waits as long, then says the same.
    func testAnAppliedStartWithoutASessionIDTurnsToCheckOnTheTower() throws {
        let replica = try snapshot(try TestPhone.replica())
        var attempt = StartAttempt(actionID: "s1", targetID: 400, params: try startParams(400))
        attempt.applied = true
        attempt.appliedAt = now
        XCTAssertEqual(StartStage.of(.target(400), attempt: attempt, snapshot: replica, now: now), .starting(sessionID: nil))
        XCTAssertEqual(
            StartStage.of(.target(400), attempt: attempt, snapshot: replica, now: now.addingTimeInterval(StartStage.recordWait)),
            .unconfirmed(sessionID: nil))
    }

    // MARK: - The tower answers before the agent runs (#4097)

    private func appliedAttempt(_ sessionID: Int64? = 7) throws -> StartAttempt {
        var attempt = StartAttempt(actionID: "s1", targetID: 400, params: try startParams(400))
        attempt.applied = true
        attempt.appliedAt = now
        attempt.sessionID = sessionID
        return attempt
    }

    /// The demo replica with session 7 not live, created at `now`.
    private func launching(_ overrides: [String: Any]) throws -> WorkbenchReplicaSnapshot {
        var replica = try snapshot(try TestPhone.replica())
        replica.sessions.append(try session(7, target: 400, record(overrides)))
        return replica
    }

    /// Session 7's fields: not live, created at `now`.
    private func record(_ overrides: [String: Any]) -> [String: Any] {
        ["live": false, "state_kind": "not_started", "created_at": Int(now.timeIntervalSince1970)]
            .merging(overrides) { _, new in new }
    }

    /// The record comes before the agent runs: the start goes on, it did not end.
    func testAStartingRecordKeepsTheStartGoing() throws {
        let replica = try launching(["starting": true])
        let created = try XCTUnwrap(replica.session(7)).createdAt
        for age in [-60, 0, StartStage.recordWait - 1] {
            let progress = try XCTUnwrap(StartProgressModel.of(
                targetID: 400, attempt: try appliedAttempt(), snapshot: replica, now: created.addingTimeInterval(age)))
            XCTAssertEqual(progress.stage, .starting(sessionID: 7), "\(age) s old")
            XCTAssertEqual(progress.caption, "Starting Claude Code")
            XCTAssertFalse(progress.isEnded)
            XCTAssertNil(progress.failure)
        }
    }

    /// The tower died mid-launch, or its last word was lost: the start neither goes on for ever nor ends.
    func testAStaleStartingRecordAsksToCheckTheTower() throws {
        let replica = try launching(["starting": true])
        let due = try XCTUnwrap(replica.session(7)).createdAt.addingTimeInterval(StartStage.recordWait)
        let progress = try XCTUnwrap(StartProgressModel.of(
            targetID: 400, attempt: try appliedAttempt(), snapshot: replica, now: due))
        XCTAssertEqual(progress.stage, .unconfirmed(sessionID: 7))
        XCTAssertEqual(progress.caption, SessionStartText.checkOnTower)
        XCTAssertFalse(progress.isEnded)
    }

    func testANotStartedRecordWithoutTheFlagStillEndsTheStart() throws {
        for overrides: [String: Any] in [[:], ["starting": false]] {
            let replica = try launching(overrides)
            XCTAssertEqual(
                StartStage.of(.target(400), attempt: try appliedAttempt(), snapshot: replica, now: now), .ended(sessionID: 7))
        }
    }

    /// The launch failed after the early answer: the record's reason shows, with a new start to send.
    func testAFailedRecordEndsTheStartWithItsReason() throws {
        let reason = "Claude Code was not found on the tower"
        let failed = try launching(["state_kind": "failed", "agent_error": reason])
        let progress = try XCTUnwrap(StartProgressModel.of(
            targetID: 400, attempt: try appliedAttempt(), snapshot: failed, now: now))
        XCTAssertEqual(progress.stage, .ended(sessionID: 7))
        XCTAssertTrue(progress.isEnded, "Start a new one")
        XCTAssertNil(progress.failedRow, "no row to try again")
        XCTAssertEqual(progress.failure, reason)
        XCTAssertEqual(progress.caption, reason)

        let silent = try XCTUnwrap(StartProgressModel.of(
            targetID: 400, attempt: try appliedAttempt(), snapshot: try launching(["state_kind": "failed"]), now: now))
        XCTAssertNil(silent.failure)
        XCTAssertEqual(silent.caption, SessionStartText.ended)
    }

    func testTheSheetOpensItsOwnStartOnce() throws {
        let applied = try appliedAttempt()
        XCTAssertTrue(StartStage.shouldOpen(sentHere: true, alreadyOpened: false, attempt: applied, hasRecord: true))
        XCTAssertFalse(StartStage.shouldOpen(sentHere: true, alreadyOpened: false, attempt: applied, hasRecord: false), "no record")
        XCTAssertFalse(StartStage.shouldOpen(sentHere: true, alreadyOpened: true, attempt: applied, hasRecord: true), "once")
        XCTAssertFalse(StartStage.shouldOpen(sentHere: false, alreadyOpened: false, attempt: applied, hasRecord: true), "opened later")

        XCTAssertFalse(StartStage.shouldOpen(sentHere: true, alreadyOpened: false, attempt: nil, hasRecord: true))
        let noID = try appliedAttempt(nil)
        XCTAssertFalse(StartStage.shouldOpen(sentHere: true, alreadyOpened: false, attempt: noID, hasRecord: true))
        let sent = StartAttempt(actionID: "s1", targetID: 400, params: try startParams(400))
        XCTAssertFalse(StartStage.shouldOpen(sentHere: true, alreadyOpened: false, attempt: sent, hasRecord: true), "not applied")
    }

    /// The spec's F2 to F4 after the automatic open: the target's caption and a reopened sheet show the reason, for a new
    /// session and a resumed one (its old record held), also when the phone saw the process run first.
    func testAFailedLaunchStillShowsAfterTheSheetOpenedTheSession() async throws {
        let reason = "Claude Code was not found on the tower"
        let stopped = record(["state_kind": "stopped", "state_at": Int(now.timeIntervalSince1970) - 600])
        for (mode, first) in [(SessionStartParams.Mode.new, ["starting": true]), (.openExisting, stopped)] {
            let (fixture, sheet) = try await openedStart(
                mode, over: try launching(first), held: mode == .openExisting ? stopped : nil)
            let subject = StartSubject.target(400)
            let running = try launching(["live": true, "state_kind": "running"])
            fixture.starter.receive(snapshot: running)
            XCTAssertNotNil(fixture.starter.attempt(subject), "\(mode): the launch may still fail")
            XCTAssertNil(try form(400, running, fixture.starter).progress, "\(mode): nothing to show while it runs")

            let failed = try launching(["state_kind": "failed", "agent_error": reason])
            fixture.starter.receive(snapshot: failed)
            let attempt = try XCTUnwrap(fixture.starter.attempt(subject), "\(mode)")
            XCTAssertEqual(attempt.baseline[7] != nil, mode == .openExisting)
            let progress = try XCTUnwrap(form(400, failed, fixture.starter).progress)
            XCTAssertEqual(progress.stage, .ended(sessionID: 7))
            XCTAssertEqual(progress.caption, reason)
            XCTAssertTrue(progress.isEnded, "Start a new one")
            XCTAssertNil(sheet.sessionToOpen(on: subject, attempt: attempt, snapshot: failed), "no second open")
        }
    }

    /// Once the agent reported a state, or the session ran and stopped unseen, nothing of the start is left.
    func testAnOpenedStartIsOverOnceItsSessionRan() async throws {
        let ran: [[String: Any]] = [["live": true, "state_kind": "working"], ["state_kind": "stopped"]]
        for record in ran {
            let (fixture, _) = try await openedStart(.new, over: try launching(["starting": true]))
            let after = try launching(record)
            fixture.starter.receive(snapshot: after)
            XCTAssertNil(fixture.starter.attempts[400])
            XCTAssertNil(try form(400, after, fixture.starter).progress)
        }
        // Already working when the sheet opens it: nothing to keep.
        let (fixture, _) = try await openedStart(.new, over: try launching(["live": true, "state_kind": "working"]))
        XCTAssertNil(fixture.starter.attempts[400])
    }

    /// The tower lists its runs less often than it reads the row: the failure of a launch may come while the record is
    /// still live.
    func testAFailedLaunchStillShowsAfterARecordThatWasStillLive() async throws {
        let reason = "Claude Code was not found on the tower"
        let (fixture, _) = try await openedStart(.new, over: try launching(["starting": true]))
        let lagging = try launching(["live": true, "state_kind": "failed", "agent_error": reason])
        fixture.starter.receive(snapshot: lagging)
        XCTAssertNotNil(fixture.starter.attempts[400], "it may be the launch's failure")
        XCTAssertNil(try form(400, lagging, fixture.starter).progress, "nothing to show while it runs")

        let failed = try launching(["state_kind": "failed", "agent_error": reason])
        fixture.starter.receive(snapshot: failed)
        XCTAssertEqual(try form(400, failed, fixture.starter).progress?.caption, reason)

        // The failure was a turn's: the next state ends the start.
        let (ran, _) = try await openedStart(.new, over: try launching(["starting": true]))
        ran.starter.receive(snapshot: lagging)
        ran.starter.receive(snapshot: try launching(["live": true, "state_kind": "working"]))
        XCTAssertNil(ran.starter.attempts[400])
    }

    /// The workbench's next task does not wait on the start whose session the sheet opened: only its end shows.
    func testAnOpenedStartWithNoTargetLeavesTheFormToTheNextTask() throws {
        let stages: [(record: [String: Any], age: TimeInterval, stage: StartStage)] = [
            (["starting": true], 0, .starting(sessionID: 7)),
            (["starting": true], StartStage.recordWait, .unconfirmed(sessionID: 7)),
            (["live": true, "state_kind": "running"], 0, .open(sessionID: 7)),
            (["state_kind": "failed", "agent_error": "Not found"], 0, .ended(sessionID: 7))
        ]
        let untargeted = StartSubject.untargeted(workbenchID: DemoSeed.acmeID)
        var attempt = try appliedAttempt()
        for (record, age, stage) in stages {
            let replica = try launching(record)
            let at = now.addingTimeInterval(age)
            func shown(_ subject: StartSubject) -> StartProgressModel? {
                StartProgressModel.of(subject, attempt: attempt, snapshot: replica, now: at)
            }
            attempt.openedEarly = false
            XCTAssertEqual(shown(untargeted)?.stage, stage, "not opened yet")
            attempt.openedEarly = true
            let ended = stage == .ended(sessionID: 7)
            XCTAssertEqual(shown(untargeted)?.stage, ended ? stage : nil, "\(stage)")
            let runs = stage == .open(sessionID: 7)
            XCTAssertEqual(shown(.target(400))?.stage, runs ? nil : stage, "a target's start holds the target")
        }
    }

    /// The sheet opens the session before it is placed, and placement may take a minute: the watch starts with the first
    /// running record, not with the open.
    func testAFailedLaunchStillShowsAfterASlowPlacement() async throws {
        let reason = "Claude Code was not found on the tower"
        var clock = now
        let (fixture, _) = try await openedStart(.new, over: try launching(["starting": true])) { clock }
        clock = now.addingTimeInterval(60)
        fixture.starter.receive(snapshot: try launching(["live": true, "state_kind": "running"]))
        XCTAssertNotNil(fixture.starter.attempts[400], "the launch may still fail")

        let failed = try launching(["state_kind": "failed", "agent_error": reason])
        fixture.starter.receive(snapshot: failed)
        let progress = try XCTUnwrap(form(400, failed, fixture.starter).progress)
        XCTAssertEqual(progress.caption, reason)
        XCTAssertTrue(progress.isEnded, "Start a new one")
    }

    /// A session that runs without a word is a launch that worked once the watch is over. Later records do not restart it.
    func testAnOpenedStartIsOverOnceItsSessionRanPastTheLaunchWatch() async throws {
        var clock = now
        let (fixture, _) = try await openedStart(.new, over: try launching(["starting": true])) { clock }
        let firstRunning = now.addingTimeInterval(60)
        let running = try launching(["live": true, "state_kind": "running"])
        for (age, stays) in [(0, true), (StartAttempt.launchWatch - 1, true), (StartAttempt.launchWatch, false)] {
            clock = firstRunning.addingTimeInterval(age)
            fixture.starter.receive(snapshot: running)
            XCTAssertEqual(fixture.starter.attempts[400] != nil, stays, "\(age) s after the first running record")
        }
    }

    /// The owner closed the session of a failed launch: its start goes with it, by the tower's answer or by the record.
    func testAnOpenedStartGoesWithItsClosedSession() async throws {
        let failed = try launching(["state_kind": "failed", "agent_error": "Not found"])
        let (byAnswer, _) = try await openedStart(.new, over: failed)
        for (outcome, session, stays) in [("kept", 7, true), ("closed", 8, true), ("closed", 7, false)] {
            var close = ActionRequestPayload(
                id: "c", kind: .sessionClose, entityID: String(session), params: [:], createdAt: now)
            close.status = .applied
            close.result = ["outcome": .string(outcome), "summary": .string("")]
            byAnswer.starter.receiveApplied(close)
            XCTAssertEqual(byAnswer.starter.attempts[400] != nil, stays, "\(outcome) \(session)")
        }

        let (byRecord, _) = try await openedStart(.new, over: failed)
        let without = try snapshot(byRecord.store)
        XCTAssertNil(without.session(7))
        byRecord.starter.receive(snapshot: without)
        XCTAssertNil(byRecord.starter.attempts[400])
        XCTAssertNil(try form(400, without, byRecord.starter).progress)
    }

    /// A start nobody opened keeps its Open session button, however often the replica changes.
    func testALiveRecordKeepsAStartThatWasNotOpened() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.start(targetID: 400, params: try startParams(400))
        try await echo(fixture, .applied, result: ["session_id": .integer(7)])
        try await poll({ fixture.starter.attempts[400]?.applied == true }, "the applied observer reached the starter")
        let live = try launching(["live": true, "state_kind": "working"])
        fixture.starter.receive(snapshot: live)
        XCTAssertEqual(try form(400, live, fixture.starter).progress?.openSessionID, 7)
    }

    /// The replica the app reads tells the starter.
    func testThePublishedReplicaReachesItsListener() async throws {
        let store = try TestPhone.replica()
        let model = WorkbenchReplicaModel()
        var seen: [Int64] = []
        model.onSnapshot = { seen = $0.sessions.map(\.id) }
        model.start(store: store)
        try await hydrate(store, [try DemoSeed.record(
            kind: .terminalSession, id: 7, json: sessionJSON(7, target: 400, [:]), modifiedAt: now)])
        try await poll({ seen == [7] }, "the published snapshot reached the listener")
    }

    /// The app's session wires its replica to its starter.
    func testTheAppsReplicaEndsAnOpenedStart() async throws {
        let hub = try HubSession(
            transport: InMemoryCloudTransport(), replicaPath: try makeReplicaPath(), backend: .inMemoryDemo,
            hubID: DemoSeed.primary.hubID, defaults: try makeDefaults(), recordingsDirectory: try makeRecordingsDirectory())
        addTeardownBlock { @MainActor in hub.stop() }
        let starter = hub.sessionStarts
        try await starter.start(targetID: 400, params: try startParams(400))
        let actionID = try XCTUnwrap(starter.attempts[400]?.actionID)
        var echo = try XCTUnwrap(hub.store.pendingActions().first { $0.id == actionID }).action
        echo.status = .applied
        echo.result = ["session_id": .integer(7)]
        starter.receiveApplied(echo)
        try starter.openedEarly(.target(400), snapshot: try launching(["starting": true]), timed: true)
        XCTAssertNotNil(starter.attempts[400])
        let live = try launching(["live": true, "state_kind": "working"])
        try XCTUnwrap(hub.workbenchReplica.onSnapshot)(live)
        XCTAssertNil(starter.attempts[400])
    }

    /// `open_existing` with the old session gone: the tower makes a new one, which is only starting.
    func testAResumeThatMakesANewSessionKeepsGoing() throws {
        let replica = try launching(["starting": true])
        var attempt = StartAttempt(actionID: "s1", targetID: 400, params: try startParams(400, mode: .openExisting))
        attempt.applied = true
        attempt.appliedAt = now
        attempt.sessionID = 7
        let created = try XCTUnwrap(replica.session(7)).createdAt
        XCTAssertEqual(StartStage.of(.target(400), attempt: attempt, snapshot: replica, now: created), .starting(sessionID: 7))
        XCTAssertEqual(
            StartStage.of(.target(400), attempt: attempt, snapshot: replica, now: created.addingTimeInterval(StartStage.recordWait)),
            .unconfirmed(sessionID: 7))
    }

    /// A resumed session whose agent is missing says so; the reason of a run from before the resume does not show.
    func testAFailedResumeShowsItsOwnReason() throws {
        func failed(_ reason: String, at: Date) throws -> WorkbenchReplicaSnapshot {
            try launching(["state_kind": "failed", "agent_error": reason, "state_at": Int(at.timeIntervalSince1970)])
        }
        let before = try failed("An older failure", at: now.addingTimeInterval(-600))
        var attempt = StartAttempt(actionID: "s1", targetID: 400, params: try startParams(400, mode: .openExisting))
        attempt.applied = true
        attempt.appliedAt = now
        attempt.sessionID = 7
        attempt.baseline = [7: try XCTUnwrap(before.session(7))]
        let waiting = try XCTUnwrap(StartProgressModel.of(targetID: 400, attempt: attempt, snapshot: before, now: now))
        XCTAssertEqual(waiting.stage, .starting(sessionID: 7))
        XCTAssertNil(waiting.failure)

        let reason = "Claude Code was not found on the tower"
        let ended = try XCTUnwrap(StartProgressModel.of(
            targetID: 400, attempt: attempt, snapshot: try failed(reason, at: now), now: now))
        XCTAssertEqual(ended.stage, .ended(sessionID: 7))
        XCTAssertEqual(ended.failure, reason)
    }

    /// Cancel while the start is still being queued: its late end does not make the sheet open the session.
    func testAStartQueuedAfterTheOwnerLeftOpensNothing() throws {
        let replica = try launching(["starting": true])
        let attempt = try appliedAttempt()
        var sheet = SheetStarts()
        sheet.leave()
        sheet.sent("s1", on: .target(400))
        XCTAssertNil(sheet.sessionToOpen(on: .target(400), attempt: attempt, snapshot: replica))

        var stayed = SheetStarts()
        stayed.sent("s1", on: .target(400))
        XCTAssertEqual(stayed.sessionToOpen(on: .target(400), attempt: attempt, snapshot: replica), 7)
        stayed.leave()
        XCTAssertNil(stayed.sessionToOpen(on: .target(400), attempt: attempt, snapshot: replica))
    }

    /// The owner picked another target while the first start was being queued: its late end leaves the second one's.
    func testALateSendKeepsTheNewerStartOnAnotherTarget() throws {
        let replica = try launching(["starting": true])
        var sheet = SheetStarts()
        sheet.sent("s1", on: .target(400))
        sheet.sent("s0", on: .target(416))
        XCTAssertEqual(sheet.sessionToOpen(on: .target(400), attempt: try appliedAttempt(), snapshot: replica), 7)
    }

    /// A start on target 400 sent from a sheet that then opened its session 7 by itself over `replica`.
    /// `held`: session 7's record in the store when the start is sent (a resume's baseline).
    private func openedStart(
        _ mode: SessionStartParams.Mode,
        over replica: WorkbenchReplicaSnapshot,
        held: [String: Any]? = nil,
        clock: @escaping () -> Date = { Date() }
    ) async throws -> (Fixture, SheetStarts) {
        let fixture = try await makeFixture(clock: clock)
        if let held {
            try await hydrate(fixture.store, [try DemoSeed.record(
                kind: .terminalSession, id: 7, json: sessionJSON(7, target: 400, held), modifiedAt: now)])
        }
        let subject = StartSubject.target(400)
        var sheet = SheetStarts()
        try await fixture.starter.start(targetID: 400, params: try startParams(400, mode: mode))
        sheet.sent(fixture.starter.attempt(subject)?.actionID, on: subject)
        try await echo(fixture, .applied, result: ["session_id": .integer(7)])
        try await poll({ fixture.starter.attempts[400]?.applied == true }, "the applied observer reached the starter")
        XCTAssertEqual(sheet.sessionToOpen(on: subject, attempt: fixture.starter.attempt(subject), snapshot: replica), 7)
        try fixture.starter.openedEarly(subject, snapshot: replica, timed: true)
        XCTAssertNil(sheet.sessionToOpen(on: subject, attempt: fixture.starter.attempt(subject), snapshot: replica), "once")
        return (fixture, sheet)
    }

    /// The tap is the start's, not its delivery's: Retry on a Not delivered start and the tower's answer keep it.
    func testTheTapTimeSurvivesAResend() async throws {
        let hub = try await WatchmanStartHub()
        let tapped = hub.clock.now
        try await hub.starter.start(targetID: WatchmanStartHub.targetID, params: try startParams(WatchmanStartHub.targetID))
        let first = try XCTUnwrap(hub.starter.attempts[WatchmanStartHub.targetID])
        XCTAssertEqual(first.tappedAt, tapped)

        try await hub.giveUp(try hub.row(.sessionStart), after: .pending)
        XCTAssertGreaterThan(hub.clock.now, tapped)
        try await hub.retry(try hub.row(.sessionStart))
        let second = try XCTUnwrap(hub.starter.attempts[WatchmanStartHub.targetID])
        XCTAssertNotEqual(second.actionID, first.actionID)
        XCTAssertEqual(second.tappedAt, tapped)

        var echo = try hub.row(.sessionStart).action
        XCTAssertEqual(echo.id, second.actionID)
        echo.status = .applied
        echo.result = ["session_id": .integer(7)]
        hub.starter.receiveApplied(echo)
        XCTAssertEqual(hub.starter.attempts[WatchmanStartHub.targetID]?.applied, true)
        XCTAssertEqual(hub.starter.attempts[WatchmanStartHub.targetID]?.tappedAt, tapped)
    }

    /// Try again on a start an older build sent, without the key: it asks for the early answer too.
    func testTryAgainAsksForTheEarlyAnswer() async throws {
        let fixture = try await makeFixture()
        let old = SessionStartParams(workbenchID: DemoSeed.acmeID, mode: .new, planFirst: true, bringForward: false)
        try await fixture.starter.start(targetID: 400, params: old)
        try await echo(fixture, .failed, reason: .conflict)
        let retried = try await fixture.starter.retry(try XCTUnwrap(fixture.store.pendingActions().first))
        XCTAssertTrue(retried)
        XCTAssertEqual(try XCTUnwrap(fixture.store.pendingActions().first).action.params["early"], .bool(true))
    }
}

private extension StartAttempt {
    /// An attempt whose tap time the test does not read.
    init(actionID: String, targetID: Int64?, params: SessionStartParams) {
        self.init(actionID: actionID, targetID: targetID, params: params, tappedAt: .distantPast)
    }
}

/// A gate the first enqueue waits on; releasing is sticky, so any later
/// waiter passes at once.
private actor Gate {
    private var released = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    func wait() async {
        if released { return }
        await withCheckedContinuation { waiters.append($0) }
    }

    func release() {
        released = true
        waiters.forEach { $0.resume() }
        waiters = []
    }
}

@MainActor
private final class Counter {
    var count: Int

    init(_ count: Int = 0) {
        self.count = count
    }
}
