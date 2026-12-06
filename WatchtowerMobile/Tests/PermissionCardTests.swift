import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// A Claude Code permission prompt on the phone (#517, spec 2026-10-17
/// §5.4, §6): the card in place of "Needs approval on the Mac", read-only
/// without the grant, Bash's confirmation, the clipped summary, Codex's
/// notice, Interrupt's gate, and the request in Now and the badge.
final class PermissionCardTests: XCTestCase {
    private let now = Date()

    private func grant(permissions: Bool = true, typing: Bool = true) -> DeviceGrant {
        DeviceGrant(
            deviceID: DemoSeed.device.deviceID, hubID: "hub", name: "Demo iPhone", scope: .private, linked: true,
            typingAllowed: typing, startSessionsAllowed: true, permissionsAllowed: permissions
        )
    }

    /// The demo snapshot with session 12 ("Board lanes", Needs approval)
    /// waiting on `request`.
    private func snapshot(_ requests: [[String: Any]] = [permissionRequestJSON(7, session: 12)]) throws -> WorkbenchReplicaSnapshot {
        var snapshot = try demoSnapshot(now: now)
        snapshot.permissionRequests = try requests.map { try mirror(PermissionRequest.self, $0) }
        return snapshot
    }

    /// What the workchat draws for the session's prompt: the card and, with
    /// no card, the composer's "Needs approval on the Mac".
    private struct Prompt {
        let permission: PermissionCardModel?
        let approvalNotice: String?
    }

    private func acmeSession(_ id: Int64, _ overrides: [String: Any]) throws -> TerminalSessionState {
        try mirror(TerminalSessionState.self, DemoSeed.JSON.session(id, workbench: DemoSeed.acmeID, overrides))
    }

    private func detail(
        _ snapshot: WorkbenchReplicaSnapshot,
        session sessionID: Int64 = 12,
        grant: DeviceGrant? = nil,
        requested: Bool = true
    ) throws -> Prompt {
        let session = try XCTUnwrap(snapshot.session(sessionID))
        let access = PermissionAccess(grant: grant ?? self.grant(), requested: requested)
        let card = PermissionCardModel.card(for: session, in: snapshot, access: access, now: now)
        let input = SessionInputModel(
            session: session, snapshot: snapshot, grant: self.grant(), typingRequested: true, delivered: nil, now: now,
            answersPermission: PermissionCardModel.answerable(session, in: snapshot, access: access)
        )
        return Prompt(permission: card, approvalNotice: card == nil ? input.approvalText : nil)
    }

    func testAPendingRequestReplacesTheApprovalNotice() throws {
        let card = try XCTUnwrap(try detail(try snapshot()).permission)

        XCTAssertNil(try detail(try snapshot()).approvalNotice, "the card stands in for the notice")
        XCTAssertEqual(card.requestID, 7)
        XCTAssertEqual(card.tool, "Bash")
        XCTAssertEqual(card.summary, "go test ./...\nRun the tests")
        XCTAssertNil(card.allowBlock)
        XCTAssertTrue(card.offersAllow)
        XCTAssertTrue(card.canAnswer)
        XCTAssertNil(card.hint)
        XCTAssertTrue(card.showsButtons, "the phone may answer: Allow once and Deny show")

        let none = try detail(try snapshot([]))
        XCTAssertNil(none.permission)
        XCTAssertEqual(none.approvalNotice, "Needs approval on the tower", "no request: the old notice")
    }

    func testWithoutTheGrantTheCardIsReadOnlyWithAHint() throws {
        let off = try XCTUnwrap(try detail(try snapshot(), grant: grant(), requested: false).permission)
        XCTAssertFalse(off.canAnswer)
        XCTAssertEqual(off.hint, .turnOn)
        XCTAssertFalse(off.showsButtons, "answering off: the request only, no disabled buttons (#1784)")

        let waiting = try XCTUnwrap(try detail(try snapshot(), grant: grant(permissions: false), requested: true).permission)
        XCTAssertFalse(waiting.canAnswer)
        XCTAssertEqual(waiting.hint, .waitingForMac(.mac))
        XCTAssertFalse(waiting.showsButtons)
        XCTAssertEqual(
            PermissionHint.waitingForMac(.mac).text,
            "Allow answering permission prompts on the Mac: Watchtower → Settings → Mobile → Allow…"
        )

        let typingOnly = try XCTUnwrap(
            try detail(try snapshot(), grant: grant(permissions: false, typing: true), requested: true).permission
        )
        XCTAssertFalse(typingOnly.canAnswer, "the typing grant never implies answers")

        let replica = try snapshot()
        let noGrant = try XCTUnwrap(PermissionCardModel.card(
            for: try XCTUnwrap(replica.session(12)), in: replica, access: PermissionAccess(grant: nil, requested: true), now: now
        ))
        XCTAssertEqual(noGrant.hint, .waitingForMac(.mac))
    }

    /// #2574 review: with the grant record unreadable, the card's hint and the composer's typing hint say so (with
    /// the hub's name) instead of "allow it on the Mac"; the workchat's access takes both from the replica.
    func testAnUnreadableGrantIsTheHintNotWaitingForTheMac() throws {
        var replica = try snapshot()
        replica.grantProblem = .unreadable
        replica.heartbeat = HeartbeatPayload(
            updatedAt: now, appVersion: "1.0", hubID: "hub", macName: "Acme Mac", flavor: .default,
            lastPublishAt: now, lastRelayAt: now, relayBacklog: 0, accounts: [], enabledAt: now, ownerUser: "_user", sharing: .none
        )
        let hubName = "Acme Mac"
        let session = try XCTUnwrap(replica.session(12))
        let access = PermissionAccess(replica: replica, deviceID: DemoSeed.device.deviceID, requested: true, inFlight: [], sentRequestID: nil)
        XCTAssertNil(access.grant)
        let card = try XCTUnwrap(PermissionCardModel.card(for: session, in: replica, access: access, now: now))
        XCTAssertEqual(card.hint, .grantProblem(.unreadable, hubName: hubName))
        XCTAssertEqual(card.hint?.text, "Couldn't read this phone's permissions from Acme Mac.")
        XCTAssertFalse(card.canAnswer)

        let live = try acmeSession(31, [:])
        var withLive = replica
        withLive.sessions.append(live)
        let input = SessionInputModel(session: live, snapshot: withLive, grant: nil, typingRequested: true, delivered: nil, now: now)
        XCTAssertEqual(input.typingHint, .grantProblem(.unreadable, hubName: hubName))
        withLive.grantProblem = nil
        let plain = SessionInputModel(session: live, snapshot: withLive, grant: nil, typingRequested: true, delivered: nil, now: now)
        XCTAssertEqual(plain.typingHint, .waitingForMac(TowerHost(withLive.heartbeat, device: nil)), "no problem: the usual wait")
    }

    /// The bar's footer points at a card this phone may answer; with no
    /// card, or a read-only one, it keeps "Needs approval on the Mac".
    func testTheBarFooterPointsAtAnAnswerableCard() throws {
        let replica = try snapshot()
        let session = try XCTUnwrap(replica.session(12))
        func footer(_ access: PermissionAccess, in snapshot: WorkbenchReplicaSnapshot) -> String? {
            SessionInputModel(
                session: session, snapshot: snapshot, grant: grant(), typingRequested: true, delivered: nil, now: now,
                answersPermission: PermissionCardModel.answerable(session, in: snapshot, access: access)
            ).approvalText
        }

        XCTAssertEqual(footer(PermissionAccess(grant: grant(), requested: true), in: replica), "Answer the request above")
        XCTAssertEqual(
            footer(PermissionAccess(grant: grant(permissions: false), requested: true), in: replica),
            "Needs approval on the tower", "a read-only card"
        )
        XCTAssertEqual(footer(PermissionAccess(grant: grant(), requested: false), in: replica), "Needs approval on the tower")
        XCTAssertEqual(footer(PermissionAccess(grant: grant(), requested: true), in: try snapshot([])), "Needs approval on the tower", "no card")
        XCTAssertFalse(
            SessionInputModel(
                session: session, snapshot: replica, grant: grant(), typingRequested: true, delivered: nil, now: now,
                answersPermission: true
            ).canSend,
            "still no send at a prompt"
        )
    }

    func testBashAllowAsksForConfirmation() throws {
        let bash = try XCTUnwrap(try detail(try snapshot()).permission)
        XCTAssertTrue(bash.confirmsAllow)
        XCTAssertEqual(bash.allowConfirmTitle, "Allow this command once?")

        let edit = try XCTUnwrap(try detail(try snapshot([
            permissionRequestJSON(8, session: 12, ["tool_name": "Edit", "summary": "/tmp/acme/main.go"])
        ])).permission)
        XCTAssertFalse(edit.confirmsAllow)
    }

    /// Owner decision (ask #268): a shortened request is Deny only, with a
    /// note pointing at the Mac.
    func testProj21_AClippedRequestOffersDenyOnly() throws {
        let clipped = try XCTUnwrap(try detail(try snapshot([
            permissionRequestJSON(9, session: 12, ["summary": String(repeating: "a", count: 2000), "summary_clipped": true])
        ])).permission)
        XCTAssertEqual(clipped.allowBlock, .clipped)
        XCTAssertFalse(clipped.offersAllow, "Allow once is not on the card")
        XCTAssertTrue(clipped.canAnswer, "Deny still is")
        XCTAssertEqual(clipped.allowBlock?.note, "Shortened — answer on your tower to allow")
        XCTAssertEqual(PermissionHint.turnOn.text, "Turn on \"Answer permission prompts from this phone\" to answer here.")
    }

    /// Owner decision (ask #268): an Edit/Write/NotebookEdit of a settings
    /// path is Deny only; another path keeps Allow once.
    func testProj21_ASettingsPathEditOffersDenyOnly() throws {
        let settings = try XCTUnwrap(try detail(try snapshot([
            permissionRequestJSON(9, session: 12, ["tool_name": "Write", "summary": "/tmp/acme/.claude/settings.local.json"])
        ])).permission)
        XCTAssertEqual(settings.allowBlock, .settingsPath)
        XCTAssertFalse(settings.offersAllow)
        XCTAssertTrue(settings.canAnswer)
        XCTAssertEqual(settings.allowBlock?.note, "Changes Watchtower or shell settings — answer on your tower to allow")

        let rc = try XCTUnwrap(try detail(try snapshot([
            permissionRequestJSON(10, session: 12, ["tool_name": "Edit", "summary": "/tmp/home/.zshrc"])
        ])).permission)
        XCTAssertFalse(rc.offersAllow)

        let plain = try XCTUnwrap(try detail(try snapshot([
            permissionRequestJSON(11, session: 12, ["tool_name": "Edit", "summary": "/tmp/acme/main.go"])
        ])).permission)
        XCTAssertTrue(plain.offersAllow)
    }

    /// The hub never publishes a Codex request; even a stray one leaves a
    /// Codex session with the old notice.
    func testCodexSessionKeepsTheNotice() throws {
        var snapshot = try snapshot([permissionRequestJSON(7, session: 30)])
        snapshot.sessions.append(try mirror(TerminalSessionState.self, DemoSeed.JSON.session(30, workbench: DemoSeed.acmeID, [
            "agent": "codex_cli", "state_kind": "needs_approval", "state_caption": "Needs approval", "state_tone": "orange"
        ])))

        let codex = try detail(snapshot, session: 30)

        XCTAssertNil(codex.permission)
        XCTAssertEqual(codex.approvalNotice, "Needs approval on the tower")
    }

    /// The Mac's `phone` key decides the card, not the agent (U5): a Codex session the Mac takes no answer for
    /// keeps the notice (ask #521), and so does a Claude session whose key says so.
    func testTheMacsPhoneKeyDecidesTheCard() throws {
        var snapshot = try snapshot([
            permissionRequestJSON(7, session: 30), permissionRequestJSON(8, session: 31), permissionRequestJSON(9, session: 32)
        ])
        let codexRow: [String: Any] = ["input": true, "input_while_working": false, "permission_answer": false, "interrupt": false]
        let claudeRow: [String: Any] = ["input": true, "input_while_working": true, "permission_answer": true, "interrupt": true]
        let approval: [String: Any] = ["state_kind": "needs_approval", "state_caption": "Needs approval", "state_tone": "orange"]
        snapshot.sessions += [
            try acmeSession(30, approval.merging(["agent": "codex_cli", "phone": codexRow]) { $1 }),
            try acmeSession(31, approval.merging(["phone": codexRow]) { $1 }),
            try acmeSession(32, approval.merging(["phone": claudeRow]) { $1 })
        ]

        XCTAssertNil(try detail(snapshot, session: 30).permission)
        XCTAssertEqual(try detail(snapshot, session: 30).approvalNotice, "Needs approval on the tower")
        XCTAssertNil(try detail(snapshot, session: 31).permission, "the key, not the agent")
        XCTAssertNotNil(try detail(snapshot, session: 32).permission)
    }

    func testInterruptOnlyWhileWorkingAndAllowedToType() throws {
        let replica = try snapshot([])
        let working = try XCTUnwrap(replica.session(10), "the demo's working session")
        func actions(
            _ session: TerminalSessionState,
            typing: Bool = true,
            requested: Bool = true,
            in snapshot: WorkbenchReplicaSnapshot? = nil
        ) -> SessionActionsModel {
            SessionActionsModel(
                session: session, snapshot: snapshot ?? replica, inFlight: [], now: now,
                grant: grant(typing: typing), typingRequested: requested
            )
        }

        XCTAssertTrue(actions(working).canInterrupt)
        XCTAssertTrue(actions(working).hasActions)
        XCTAssertFalse(actions(working, typing: false).canInterrupt, "the tower has not allowed typing")
        XCTAssertFalse(actions(working, requested: false).canInterrupt, "the phone's typing toggle is off")
        for id: Int64 in [11, 12, 13, 20] {
            let session = try XCTUnwrap(replica.session(id))
            XCTAssertFalse(actions(session).canInterrupt, "session \(id) is \(session.stateKind.rawValue)")
        }
        let codex = try mirror(TerminalSessionState.self, DemoSeed.JSON.session(31, workbench: DemoSeed.acmeID, [
            "agent": "codex_cli", "state_kind": "working", "state_caption": "Working", "state_tone": "green"
        ]))
        XCTAssertFalse(actions(codex).canInterrupt, "an older Mac interrupts Claude sessions only")
        let codexRow: [String: Any] = ["input": true, "input_while_working": false, "permission_answer": false, "interrupt": false]
        let workingJSON: [String: Any] = ["state_kind": "working", "state_caption": "Working", "state_tone": "green"]
        let macCodex = try acmeSession(31, workingJSON.merging(["agent": "codex_cli", "phone": codexRow]) { $1 })
        XCTAssertFalse(actions(macCodex).canInterrupt, "the tower takes no Esc for Codex (ask #523)")
        let refusedClaude = try acmeSession(31, workingJSON.merging(["phone": codexRow]) { $1 })
        XCTAssertFalse(actions(refusedClaude).canInterrupt, "the key, not the agent")
        let atPrompt = try snapshot([permissionRequestJSON(7, session: 10)])
        XCTAssertFalse(actions(working, in: atPrompt).canInterrupt, "at a prompt the phone offers Deny, never Esc")
        XCTAssertFalse(
            SessionActionsModel(
                session: working, snapshot: replica, inFlight: [SessionInputSender.interruptKey(10)], now: now,
                grant: grant(), typingRequested: true
            ).canInterrupt,
            "one interrupt at a time"
        )
    }

    /// #2577: the tower's session_stop takes the typing grant, as an
    /// interrupt does, so Stop is offered on the same terms: the tower's
    /// Allow and the phone's own typing toggle, on a live session.
    func testStopTakesTheSameTypingTermsAsInterrupt() throws {
        let replica = try snapshot([])
        let working = try XCTUnwrap(replica.session(10), "the demo's working session")
        func actions(_ grant: DeviceGrant?, requested: Bool = true) -> SessionActionsModel {
            SessionActionsModel(session: working, snapshot: replica, inFlight: [], now: now, grant: grant, typingRequested: requested)
        }

        XCTAssertTrue(actions(grant()).canStop)
        XCTAssertFalse(actions(grant(typing: false)).canStop, "the tower has not allowed typing")
        XCTAssertFalse(actions(grant(), requested: false).canStop, "the phone's typing toggle is off")
        XCTAssertFalse(actions(nil).canStop, "no grant read yet")
        for model in [actions(grant(typing: false)), actions(grant(), requested: false), actions(nil)] {
            XCTAssertEqual(model.canStop, model.canInterrupt, "Stop and Interrupt share the typing terms")
            XCTAssertFalse(model.hasActions)
        }
        let stopping = SessionActionsModel(
            session: working, snapshot: replica, inFlight: [SessionStarter.stopKey(10)], now: now,
            grant: grant(), typingRequested: true
        )
        XCTAssertFalse(stopping.canStop, "one stop at a time")
    }

    func testAPendingRequestShowsInNowAndTheBadge() throws {
        let replica = try snapshot([permissionRequestJSON(7, session: 12, [
            "summary": "rm -rf build\nClean the build", "created_at": DemoSeed.JSON.stamp(now.addingTimeInterval(-60))
        ])])

        let model = NowModel(snapshot: replica, linked: true, now: now)

        let row = try XCTUnwrap(model.waitingForYou.first)
        XCTAssertEqual(row.title, "Needs approval: Bash")
        XCTAssertEqual(row.code, "rm -rf build")
        XCTAssertEqual(row.meta, "Acme · Board lanes")
        XCTAssertEqual(row.age, "1m")
        XCTAssertEqual(row.destination, .session(12), "it opens the session's card")
        XCTAssertEqual(model.waitingForYou.filter { if case .session = $0.id { false } else { true } }.count, 4, "with the three open asks")
        XCTAssertEqual(replica.openAskCount, 4, "the Workbench badge counts it")
        XCTAssertEqual(try snapshot([]).openAskCount, 3)
        XCTAssertEqual(replica.pendingPermission(for: 12)?.id, 7)
        XCTAssertNil(replica.pendingPermission(for: 11))
    }
}
