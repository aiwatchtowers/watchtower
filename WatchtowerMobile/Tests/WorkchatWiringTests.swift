import SwiftUI
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The session screen is the workchat (spec §5.3, §5.4; mockups 3, 4, 8):
/// the chat watch on open, the state line with its timer, the permission
/// card and open asks at the foot of the feed, the composer's states, the
/// queued caption of a line sent while the agent works, and the actions
/// menu that reaches the report.
@MainActor
final class WorkchatWiringTests: XCTestCase {
    private let now = Date()

    private func grant(typing: Bool = true, permissions: Bool = true) -> DeviceGrant {
        DeviceGrant(
            deviceID: DemoSeed.device.deviceID, hubID: "hub", name: "Demo iPhone", scope: .private, linked: true,
            typingAllowed: typing, startSessionsAllowed: true, permissionsAllowed: permissions
        )
    }

    private func snapshot(requests: [[String: Any]] = [], heartbeatAt: Date? = nil) throws -> WorkbenchReplicaSnapshot {
        var snapshot = try demoSnapshot(now: now)
        snapshot.permissionRequests = try requests.map { try mirror(PermissionRequest.self, $0) }
        let beat = heartbeatAt ?? now
        snapshot.heartbeat = HeartbeatPayload(
            updatedAt: beat, appVersion: "1.0", hubID: "hub", macName: "Acme Mac", flavor: .default,
            lastPublishAt: beat, lastRelayAt: beat, relayBacklog: 0, accounts: [],
            enabledAt: beat, ownerUser: "_user", sharing: .none
        )
        return snapshot
    }

    private func session(_ id: Int64, _ overrides: [String: Any] = [:]) throws -> TerminalSessionState {
        try mirror(TerminalSessionState.self, DemoSeed.JSON.session(id, workbench: DemoSeed.acmeID, overrides))
    }

    private func model(
        _ session: TerminalSessionState,
        _ snapshot: WorkbenchReplicaSnapshot,
        typing: Bool = true,
        chat: SessionChat? = nil,
        finish: SessionInputDelivery? = nil
    ) -> WorkchatModel {
        let access = PermissionAccess(grant: grant(typing: typing), requested: true)
        let input = SessionInputModel(
            session: session, snapshot: snapshot, grant: grant(typing: typing), typingRequested: true, delivered: nil, now: now,
            answersPermission: PermissionCardModel.answerable(session, in: snapshot, access: access)
        )
        return WorkchatModel(
            session: session, chat: chat, snapshot: snapshot, input: input,
            permission: PermissionCardModel.card(for: session, in: snapshot, access: access, now: now),
            mac: .of(heartbeat: snapshot.heartbeat, linked: true, now: now), now: now, finishDelivery: finish
        )
    }

    // MARK: - The chat watch

    func testOpeningTheSessionStartsTheChatWatch() async throws {
        var sent: [String] = []
        let requester = SessionChatRequester(ticks: { AsyncStream { _ in } }, send: { sent.append("\($0.sessionID)/\($0.agentID ?? "-")") })
        let chat = WorkchatView.chatModel(sessionID: 10, store: try TestPhone.replica(), requester: requester) { _, _ in }

        XCTAssertNil(chat.agentID, "the workchat is the session's main chat")
        chat.appeared()
        try await poll({ sent == ["10/-"] }, "opening the session asked the tower for its chat")
        chat.disappeared()
    }

    // MARK: - The confirm samples (#4099)

    /// The scene's phase, moved by a test.
    @Observable
    final class Scene {
        var phase = ScenePhase.active
    }

    private struct InScene<Screen: View>: View {
        let scene: Scene
        let screen: Screen

        var body: some View { screen.environment(\.scenePhase, scene.phase) }
    }

    /// The tower writes a session's chat of these owner lines, dated ahead of what a test sent.
    private func writeChat(_ demo: DemoReplica, session: Int64, _ lines: [String]) async throws {
        let at = Date().addingTimeInterval(60)
        let entries: [[String: Any]] = lines.map { ["id": $0, "kind": "owner", "at": DemoSeed.JSON.stamp(at), "text": $0] }
        let json: [String: Any] = ["session_id": session, "live": true, "entries_more": 0, "entries": entries]
        try await demo.hub.save([DemoSeed.record(kind: .sessionChat, id: session, json: json, modifiedAt: at)])
        try await demo.sync()
    }

    /// Session 17 has no chat in the demo: its open and the line sent before the stay in the background still wait when
    /// the app comes back. The line sent after it is timed, so the feed did reach the screen.
    func testBackgroundDropsWhatTheWorkchatWaitsFor() async throws {
        let demo = try await DemoReplica.make(self, now: Date())
        let root = try await WorkbenchHostedDemo.root(self)
        let env = root.env
        func send(_ text: String) async throws {
            _ = try await env.sessionInputs.send(sessionID: 17, text: text)
            try await pollBounded({
                env.workbenchReplica.snapshot.pending.contains { $0.action.params["text"] == .string(text) }
            }, "the line never came to the outbox")
        }
        var samples: [ActionKind] = []
        let scene = Scene()
        let ticks: () -> AsyncStream<Void> = { AsyncStream { _ in } }
        let requester = SessionChatRequester(ticks: ticks, send: { _ in }) // swiftlint:disable:this trailing_closure
        let screen = WorkchatView(replica: env.workbenchReplica, sessionID: 17, store: demo.store, requester: requester) { kind, _ in
            samples.append(kind)
        }
        let host = HostedStack(InScene(scene: scene, screen: screen), env: env, linking: root.linking)
        defer { host.close() }
        _ = host.pump { false }
        try await send("Before.")
        _ = host.pump { false }
        scene.phase = .background
        _ = host.pump { false }
        scene.phase = .active
        _ = host.pump { false }
        try await send("After.")
        _ = host.pump { false }

        try await writeChat(demo, session: 17, ["Before.", "After."])
        try await pollBounded({ samples.contains(.sessionInput) }, "the line sent after the return was not timed")
        XCTAssertEqual(samples, [.sessionInput], "neither the open nor the line sent before")
    }

    /// The subagent's chat drops its open the same way; its first frame says the record did reach the screen.
    func testBackgroundDropsTheSubagentChatsOpen() async throws {
        let demo = try await DemoReplica.make(self, now: Date())
        let root = try await WorkbenchHostedDemo.root(self)
        var samples: [ActionKind] = []
        let scene = Scene()
        let timings = SessionChatOpenTimings()
        let ticks: () -> AsyncStream<Void> = { AsyncStream { _ in } }
        let requester = SessionChatRequester(ticks: ticks, timings: timings, send: { _ in }) // swiftlint:disable:this trailing_closure
        let screen = SessionChatView(
            replica: root.env.workbenchReplica, route: SessionChatRoute(sessionID: 17, agentID: nil),
            store: demo.store, requester: requester
        ) { kind, _ in samples.append(kind) }
        let host = HostedStack(InScene(scene: scene, screen: screen), env: root.env, linking: root.linking)
        defer { host.close() }
        _ = host.pump { false }
        scene.phase = .background
        _ = host.pump { false }
        scene.phase = .active
        _ = host.pump { false }

        try await writeChat(demo, session: 17, ["Look around."])
        try await host.settle { timings.last?.firstFrameMs != nil }
        XCTAssertEqual(samples, [])
    }

    /// "Session not found" confirms no open, also when the session comes later and its chat is drawn.
    func testAMissingSessionsOpenIsNotTimed() async throws {
        let demo = try await DemoReplica.make(self, now: Date())
        try await writeChat(demo, session: 99, ["Hello."])
        let (root, publish) = try await WorkbenchHostedDemo.publishing(self)
        let env = root.env
        XCTAssertNil(env.workbenchReplica.snapshot.session(99), "the replica was read and has no such session")
        var samples: [ActionKind] = []
        let timings = SessionChatOpenTimings()
        let ticks: () -> AsyncStream<Void> = { AsyncStream { _ in } }
        let requester = SessionChatRequester(ticks: ticks, timings: timings, send: { _ in }) // swiftlint:disable:this trailing_closure
        let screen = WorkchatView(replica: env.workbenchReplica, sessionID: 99, store: demo.store, requester: requester) { kind, _ in
            samples.append(kind)
        }
        let host = HostedStack(screen, env: env, linking: root.linking)
        defer { host.close() }
        _ = host.pump { false }

        let json = DemoSeed.JSON.session(99, workbench: DemoSeed.acmeID)
        try await publish([DemoSeed.record(kind: .terminalSession, id: 99, json: json, modifiedAt: Date())])
        try await pollBounded({ env.workbenchReplica.snapshot.session(99) != nil }, "the session never came")
        try await host.settle { timings.last?.firstFrameMs != nil }
        XCTAssertEqual(samples, [])
    }

    /// A chat opened before the replica's first read (a cold start) has no session yet; that is not a missing one.
    func testAnOpenBeforeTheFirstReadIsTimed() async throws {
        let demo = try await DemoReplica.make(self, now: Date())
        let json = DemoSeed.JSON.session(17, workbench: DemoSeed.acmeID)
        try await demo.hub.save([DemoSeed.record(kind: .terminalSession, id: 17, json: json, modifiedAt: Date())])
        try await writeChat(demo, session: 17, ["Hello."])
        let root = try await WorkbenchHostedDemo.root(self)
        let replica = WorkbenchReplicaModel()
        var samples: [ActionKind] = []
        let timings = SessionChatOpenTimings()
        let ticks: () -> AsyncStream<Void> = { AsyncStream { _ in } }
        let requester = SessionChatRequester(ticks: ticks, timings: timings, send: { _ in }) // swiftlint:disable:this trailing_closure
        let screen = WorkchatView(replica: replica, sessionID: 17, store: demo.store, requester: requester) { kind, _ in
            samples.append(kind)
        }
        let host = HostedStack(screen, env: root.env, linking: root.linking)
        defer { host.close() }
        _ = host.pump { false }
        XCTAssertFalse(replica.hasRead)

        replica.start(store: demo.store)
        try await pollBounded({ replica.hasRead }, "the replica was never read")
        try await host.settle { timings.last?.firstFrameMs != nil }
        XCTAssertEqual(samples, [.sessionChatRequest])
    }

    /// The first read comes while the chat is open and is empty: now the session is missing, also when it comes later.
    func testAnOpenIsNotTimedAfterAReadWithoutItsSession() async throws {
        let demo = try await DemoReplica.make(self, now: Date())
        try await writeChat(demo, session: 99, ["Hello."])
        let root = try await WorkbenchHostedDemo.root(self)
        let store = try makePoolStore()
        let transport = InMemoryCloudTransport()
        let replica = WorkbenchReplicaModel()
        var samples: [ActionKind] = []
        let timings = SessionChatOpenTimings()
        let ticks: () -> AsyncStream<Void> = { AsyncStream { _ in } }
        let requester = SessionChatRequester(ticks: ticks, timings: timings, send: { _ in }) // swiftlint:disable:this trailing_closure
        let screen = WorkchatView(replica: replica, sessionID: 99, store: demo.store, requester: requester) { kind, _ in
            samples.append(kind)
        }
        let host = HostedStack(screen, env: root.env, linking: root.linking)
        defer { host.close() }
        _ = host.pump { false }
        replica.start(store: store)
        try await pollBounded({ replica.hasRead }, "the empty replica was never read")
        _ = host.pump { false }

        let json = DemoSeed.JSON.session(99, workbench: DemoSeed.acmeID)
        try await TestPhone.hub(over: transport).save([DemoSeed.record(kind: .terminalSession, id: 99, json: json, modifiedAt: Date())])
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()
        try await pollBounded({ replica.snapshot.session(99) != nil }, "the session never came")
        try await host.settle { timings.last?.firstFrameMs != nil }
        XCTAssertEqual(samples, [])
    }

    func testWorkchatFeedHasNoAgentRows() throws {
        let marker = SessionChat.Entry(
            id: "s1", kind: .subagent, text: "",
            subagent: .init(agentID: "a", toolUseID: "t", type: "Explore", description: "Look", status: "running")
        )
        let chat = SessionChat(sessionID: 10, live: true, entries: [SessionChat.Entry(id: "o1", kind: .owner, text: "hi"), marker])
        let replica = try snapshot()
        let workchat = model(try session(10), replica, chat: chat)

        XCTAssertEqual(workchat.entries.map(\.id), ["o1"])
        XCTAssertEqual(workchat.agents.badge, .working(1))
    }

    // MARK: - Header

    func testStateLineShowsTimerWhileWorking() throws {
        let working = try session(10, [
            "title": "Session report", "state_kind": "working", "state_caption": "Working",
            "state_at": DemoSeed.JSON.stamp(now.addingTimeInterval(-194))
        ])
        let workchat = model(working, try snapshot())

        XCTAssertEqual(workchat.title, "Session report")
        XCTAssertEqual(workchat.workbenchName, "Acme")
        XCTAssertEqual(workchat.stateLine.visibleText, "Working · 3:14")
        XCTAssertFalse(workchat.stateLine.isWaiting)

        let asleep = model(working, try snapshot(heartbeatAt: now.addingTimeInterval(-3_600)))
        XCTAssertEqual(asleep.stateLine.visibleText, "Working · as of 1 h ago", "the tower away stops the count")
        XCTAssertEqual(asleep.composer, .macAway("Waiting for your tower"))
    }

    // MARK: - The foot of the feed

    func testPermissionCardSitsAboveTheComposer() throws {
        let replica = try snapshot(requests: [permissionRequestJSON(7, session: 12)])
        let waiting = model(try XCTUnwrap(replica.session(12)), replica)

        XCTAssertEqual(waiting.permission?.requestID, 7)
        XCTAssertEqual(waiting.stateLine.visibleText.hasPrefix("Needs approval"), true)
        XCTAssertTrue(waiting.stateLine.isWaiting)
        XCTAssertEqual(waiting.composer, .approval("Answer the request above"), "the composer points at the card")

        let codexLike = model(try XCTUnwrap(replica.session(12)), try snapshot())
        XCTAssertNil(codexLike.permission)
        XCTAssertEqual(codexLike.composer, .approval("Needs approval on the tower"), "no card: the tower answers it")
    }

    func testOpenAsksShowInline() throws {
        let replica = try snapshot()
        let workchat = model(try XCTUnwrap(replica.session(11)), replica)

        XCTAssertEqual(workchat.inlineAsks.map(\.destination), [.ask(111), .ask(109)], "the session's open asks, newest first")
        XCTAssertEqual(workchat.askOptions[109], [
            InlineAskOption(id: "Archive Closed Targets Now", label: "Archive Closed Targets Now", isRecommended: true),
            InlineAskOption(id: "Archive Now", label: "Archive Now")
        ], "a quick question answers in place")
        XCTAssertNil(workchat.askOptions[111], "a check opens its form")
    }

    // MARK: - The composer

    func testSentWhileBusyShowsQueuedCaption() async throws {
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let inputs = SessionInputSender.sending(through: outbox, store: store)
        let answerer = AskAnswerer.sending(through: outbox, store: store, drafts: AskDraftStore())
        await outbox.setAppliedObserver(HubSession.appliedObserver(
            askAnswerer: answerer, sessionStarts: SessionStarter.sending(through: outbox, store: store) { _, _ in }, sessionInputs: inputs
        ))
        try await inputs.send(sessionID: 10, text: "And keep the old header for sessions without a PR.")
        var echo = try XCTUnwrap(store.pendingActions().first).action
        echo.status = .applied
        echo.result = ["delivery": .string("submitted"), "while_busy": .bool(true)]
        try await outbox.applyEcho(echo)

        try await poll({ inputs.lineDeliveries[echo.id] != nil }, "the applied echo arrived")
        XCTAssertEqual(inputs.lineDeliveries[echo.id]?.caption(for: try session(10)), "Queued · the agent reads it at its next step")
        XCTAssertEqual(SessionInputDelivery.submitted.caption(for: try session(10)), "Sent")
        XCTAssertEqual(SessionInputModel.heldText(.agentBusy), "Queued · sends when the agent stops")
    }

    /// A Mac older than the `phone` key takes phone lines and Finish for Claude sessions only (PROJ-16): its Codex
    /// session gets no composer, and the bar says where to write instead.
    func testAnOlderMacsCodexSessionHasNoComposer() throws {
        let replica = try snapshot()
        let claude = model(try session(10, ["state_kind": "working"]), replica)
        let codexSession = try session(10, ["state_kind": "working", "agent": "codex_cli"])
        let codex = model(codexSession, replica)

        XCTAssertEqual(claude.composer, .ready, "a Claude session takes a line while it works")
        XCTAssertEqual(codex.composer, .hidden(.macOnly(.codexCLI)))
        XCTAssertEqual(SessionInputModel.TypingHint.macOnly(.codexCLI).text, "Write to Codex sessions on the tower.")
        let input = SessionInputModel(
            session: codexSession, snapshot: replica, grant: grant(typing: true), typingRequested: true, delivered: nil, now: now
        )
        XCTAssertFalse(input.showsBar)
        XCTAssertFalse(input.showsFinish, "no Finish either: the tower refuses it for a Codex session")
        XCTAssertEqual(ComposerBarModel(text: "", mode: .message).placeholder, "Message the session…")
        XCTAssertEqual(model(try session(10), replica, typing: false).composer, .hidden(.waitingForMac(.mac)))
        XCTAssertEqual(model(try session(15, ["live": false, "state_kind": "stopped"]), replica).composer, .hidden(nil))
    }

    /// The Mac's `phone` key decides the composer and Finish, not the agent (U5): a Codex session the Mac takes
    /// lines for gets both, even while it works (the Mac holds the line until the agent is idle, ask #523), and a
    /// session whose key says no input gets neither, whatever its agent.
    func testTheMacsPhoneKeyDecidesTheComposer() throws {
        let replica = try snapshot()
        let codexRow: [String: Any] = ["input": true, "input_while_working": false, "permission_answer": false, "interrupt": false]
        let codexSession = try session(10, ["state_kind": "working", "agent": "codex_cli", "phone": codexRow])
        XCTAssertEqual(model(codexSession, replica).composer, .ready)
        let input = SessionInputModel(
            session: codexSession, snapshot: replica, grant: grant(typing: true), typingRequested: true, delivered: nil, now: now
        )
        XCTAssertTrue(input.showsBar)
        XCTAssertTrue(input.showsFinish)
        XCTAssertEqual(model(codexSession, replica, typing: false).composer, .hidden(.waitingForMac(.mac)))

        let none: [String: Any] = ["input": false, "input_while_working": false, "permission_answer": false, "interrupt": false]
        let refused = try session(10, ["state_kind": "working", "phone": none])
        XCTAssertEqual(model(refused, replica).composer, .hidden(.macOnly(.claudeCode)))
        XCTAssertEqual(SessionInputModel.TypingHint.macOnly(.claudeCode).text, "Write to this session on the tower.")
        XCTAssertFalse(
            SessionInputModel(
                session: refused, snapshot: replica, grant: grant(typing: true), typingRequested: true, delivered: nil, now: now
            ).showsFinish
        )
    }

    func testAStaleHeartbeatShowsMacAsleepAndHoldsTheComposerCaption() throws {
        let lastSeen = now.addingTimeInterval(-2_400)
        let replica = try snapshot(heartbeatAt: lastSeen)
        let asleep = model(try XCTUnwrap(replica.session(10)), replica)

        XCTAssertEqual(asleep.banner?.title, "Acme Mac is asleep")
        XCTAssertEqual(asleep.banner?.text, "Acme Mac is asleep · last seen 40 min ago. New lines go when it wakes.")
        XCTAssertEqual(asleep.stateLine.visibleText, "Working · running tests · as of 40 min ago")
        XCTAssertEqual(asleep.composer, .macAway("Waiting for your tower"))
        XCTAssertEqual(asleep.composer.bar?.note, "Waiting for your tower")
        XCTAssertNil(model(try XCTUnwrap(replica.session(10)), try snapshot()).banner, "no banner while the tower is online")
    }

    func testQueuedCaptionOnlyForSessionsThatTakeALineWhileWorking() async throws {
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let inputs = SessionInputSender.sending(through: outbox, store: store)
        let answerer = AskAnswerer.sending(through: outbox, store: store, drafts: AskDraftStore())
        await outbox.setAppliedObserver(HubSession.appliedObserver(
            askAnswerer: answerer, sessionStarts: SessionStarter.sending(through: outbox, store: store) { _, _ in }, sessionInputs: inputs
        ))
        try await inputs.send(sessionID: 10, text: "Also bump the version.")
        var echo = try XCTUnwrap(store.pendingActions().first).action
        echo.status = .applied
        echo.result = ["delivery": .string("submitted"), "while_busy": .bool(true)]
        try await outbox.applyEcho(echo)

        try await poll({ inputs.lineDeliveries[echo.id] != nil }, "the applied echo arrived")
        let delivery = try XCTUnwrap(inputs.lineDeliveries[echo.id])
        XCTAssertEqual(delivery.caption(for: try session(10)), "Queued · the agent reads it at its next step")
        XCTAssertEqual(delivery.caption(for: try session(10, ["agent": "codex_cli"])), "Sent", "an older Mac's Codex session")
        let codexRow: [String: Any] = ["input": true, "input_while_working": false, "permission_answer": false, "interrupt": false]
        XCTAssertEqual(
            delivery.caption(for: try session(10, ["agent": "codex_cli", "phone": codexRow])), "Sent",
            "the tower holds a Codex line until idle, so it never goes while busy (PROJ-16)"
        )
    }

    func testAnAppliedFinishSaysWhereItWent() async throws {
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let inputs = SessionInputSender.sending(through: outbox, store: store)
        let answerer = AskAnswerer.sending(through: outbox, store: store, drafts: AskDraftStore())
        await outbox.setAppliedObserver(HubSession.appliedObserver(
            askAnswerer: answerer, sessionStarts: SessionStarter.sending(through: outbox, store: store) { _, _ in }, sessionInputs: inputs
        ))
        try await inputs.finish(sessionID: 10)
        var echo = try XCTUnwrap(store.pendingActions().first).action
        echo.status = .applied
        echo.result = ["delivery": .string("submitted")]
        try await outbox.applyEcho(echo)

        try await poll({ inputs.finishDeliveries[10] != nil }, "the applied finish arrived")
        let replica = try snapshot()
        let workchat = model(try XCTUnwrap(replica.session(10)), replica, finish: inputs.finishDeliveries[10])
        XCTAssertEqual(workchat.finishNotice, "Finish · Sent to the session")
        XCTAssertNil(model(try XCTUnwrap(replica.session(10)), replica).finishNotice)

        try await inputs.send(sessionID: 10, text: "One more thing.")
        XCTAssertNil(inputs.finishDeliveries[10], "a new line clears the finish notice")
    }

    func testSubagentScreenHasNoComposer() {
        XCTAssertTrue(WorkchatView.screen.hasComposer)
        XCTAssertFalse(SessionChatView.screen.hasComposer, "a subagent's chat is read-only")
    }

    // MARK: - The actions menu

    func testReportIsReachableFromTheMenu() throws {
        let replica = try snapshot()
        let live = try XCTUnwrap(replica.session(10))
        let actions = SessionActionsModel(
            session: live, snapshot: replica, inFlight: [], now: now, showsFinish: true, grant: grant(), typingRequested: true
        )
        XCTAssertEqual(WorkchatModel.menu(actions: actions, targetID: 430), [.stop, .finish, .interrupt, .report, .openTarget(430), .close])
        XCTAssertEqual(WorkchatMenuItem.report.title, "Report and timeline")

        let stopped = try XCTUnwrap(replica.session(15))
        let none = SessionActionsModel(session: stopped, snapshot: replica, inFlight: [], now: now)
        XCTAssertEqual(WorkchatModel.menu(actions: none, targetID: nil), [.report], "a stopped session still has its report")
        XCTAssertEqual(
            WorkchatModel.menu(actions: none, targetID: 430, handsOver: true), [.report, .openTarget(430), .handToWatchman],
            "Hand to Watchman last, only while the tower offers it")
        XCTAssertEqual(WorkchatMenuItem.handToWatchman.title, "Hand to Watchman")
    }
}
