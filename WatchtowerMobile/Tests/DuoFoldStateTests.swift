import ChatUI
import SwiftUI
import UIKit
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// What a fold keeps (iPhone Duo spec §7, A3): a resize between the outer display and the inner one builds each
/// tab's columns again, and with them every view inside. A sheet with typed text sits on its tab's host
/// (`TabSheetHost`) above the columns, so it stays up with its text; a sheet that only shows something closes; a
/// screen a detail pushed itself is kept in `AppNavigation.localPushes`; the chat and ask drafts live in their
/// stores; the recorder's cover sits on `RootTabView`.
@MainActor
final class DuoFoldStateTests: XCTestCase {
    private static let typed = "duo-draft"

    override func setUp() {
        super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() {
        HostedStack.setAccessibilityAutomation(false)
        super.tearDown()
    }

    private func hosted(_ view: some View, size: CGSize = DuoLayoutTests.phone) async throws -> (AppRoot, HostedStack) {
        let root = try await WorkbenchHostedDemo.root(self)
        let host = HostedStack(view, env: root.env, linking: root.linking, size: size)
        return (root, host)
    }

    // MARK: - Sheets with typed text

    /// The Board's New target: its title typed at 402 is still there at 951.
    func testFoldKeepsNewTargetSheetText() async throws {
        try await assertFoldKeepsText(in: .workbench) { root, host in
            root.env.navigation.workbenchSegments[DemoSeed.acmeID] = .board
            root.env.navigation.workbenchPath = [DuoLayoutTests.acme]
            try await DuoLayoutTests.turn(host, "the Board is up") { Self.shows("New target", in: host) }
            DuoLayoutTests.tapBarButton("New target", in: host)
        }
    }

    /// The Sessions segment's New session.
    func testFoldKeepsStartSessionSheetText() async throws {
        try await assertFoldKeepsText(in: .workbench) { root, host in
            root.env.navigation.workbenchSegments[DemoSeed.acmeID] = .sessions
            root.env.navigation.workbenchPath = [DuoLayoutTests.acme]
            try await DuoLayoutTests.turn(host, "the Sessions list is up") { Self.shows("New session", in: host) }
            DuoLayoutTests.tapBarButton("New session", in: host)
        }
    }

    /// A target's Watchman button (#3675): the start sheet opens on the host as Watchman's, and a fold keeps it so,
    /// with its text.
    func testFoldKeepsWatchmanStartSheetText() async throws {
        var navigation: AppNavigation?
        // The brief comes filled with the target's line; the typing goes after it.
        try await assertFoldKeepsText(in: .workbench, prefilled: "Work on target #434.", open: { root, host in
            navigation = root.env.navigation
            root.env.navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.target(434)]
            try await DuoLayoutTests.turn(host, "the target's Watchman button") {
                WorkbenchHostedDemo.activate(WatchmanPhoneText.watchmanAccessibility)
            }
        }, after: {
            guard case let .startSession(request)? = navigation?.sheet[.workbench] else {
                return XCTFail("the start sheet on the host")
            }
            XCTAssertEqual(request.runner, .watchman, "still Watchman's start after the fold")
        })
    }

    /// A ref row's Reply in the Inbox.
    func testFoldKeepsReplySheetText() async throws {
        try await assertFoldKeepsText(in: .inbox) { root, host in
            _ = try await DuoLayoutTests.firstCard(root.env, test: self)
            root.env.navigation.inboxPath = NavigationPath([InboxRoute.row(cardID: DemoSeed.Inbox.waitingForMe, row: "inbox_item:301")])
            try await DuoLayoutTests.turn(host, "Reply takes the tap") { WorkbenchHostedDemo.activate(InboxText.reply) }
        }
    }

    /// An automation's start form, from the Automations segment's Run.
    func testFoldKeepsAutomationsStartFormSheetText() async throws {
        try await assertFoldKeepsText(in: .workbench) { root, host in
            let navigation = root.env.navigation
            navigation.workbenchSegments[DemoSeed.acmeID] = .automations
            navigation.workbenchPath = [DuoLayoutTests.acme]
            try await DuoLayoutTests.turn(host, "the Automations segment shows") { navigation.automationRuns[DemoSeed.acmeID] != nil }
            let release = try XCTUnwrap(root.env.workbenchReplica.snapshot.workbench(DemoSeed.acmeID)?.automations?.first)
            let withForm = WorkbenchAutomation(
                id: release.id, name: release.name, kind: release.kind, asksFirst: true, state: release.state,
                lastRunStatus: release.lastRunStatus, lastRunAt: release.lastRunAt, inputs: [Self.textField])
            try XCTUnwrap(navigation.automationRuns[DemoSeed.acmeID]).tap(withForm)
        }
    }

    /// An Inbox card's Run Now with a start form, tapped in the card's menu.
    func testFoldKeepsInboxCardStartFormSheetText() async throws {
        try await assertFoldKeepsText(in: .inbox) { root, host in
            try await Self.openRunNow(root.env, host, test: self)
        }
    }

    /// Correct… on a Watchman decision, tapped on the decision's screen.
    func testFoldKeepsWatchmanCorrectionSheetText() async throws {
        try await assertFoldKeepsText(in: .workbench) { root, host in
            let navigation = root.env.navigation
            let decision = WatchmanSession.Decision(
                itemID: 12, messageID: 9001, sessionID: 10, question: "Keep the v1 reader?", choice: "Keep it")
            let goal = WatchmanSession.Goal(targetID: 430, text: "Ship the reader", revision: 1, criteria: [], decisions: [decision])
            root.env.watchmanSessions.receive(.init(records: [10: WatchmanSession(
                sessionID: 10, targetID: 430, armed: false, since: nil, goal: goal, merging: .stored(.umbrella))], rows: []))
            navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(10)]
            navigation.setLocalPush(WatchmanRoute.decision(12), for: LocalPushKey(tab: .workbench, slot: "session-10-watchman", scope: "d0"))
            try await DuoLayoutTests.turn(host, "Correct… takes the tap") { WorkbenchHostedDemo.activate(WatchmanPhoneText.correct) }
        }
    }

    /// The hand-over's goal form.
    func testFoldKeepsWatchmanGoalSheetText() async throws {
        var kept: WatchmanSessionViewModel?
        try await assertFoldKeepsText(in: .workbench) { root, _ in
            root.env.navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(10)]
            let model = WatchmanSessionViewModel(
                sessionID: 10,
                link: .init(send: { _, _, _, _ in }, dismiss: { _ in }, withdraw: { _ in }, sendError: { _ in "" }, undelivered: { "" }),
                now: { Date() },
                wait: { _ in try await sleepUntilCancelled() })
            // Only a session whose agent Watchman can take is handed over (main's agent rule).
            model.receive(agent: .claudeCode)
            model.receive(record: WatchmanSession(sessionID: 10, targetID: 430, armed: false, since: nil, goal: nil,
                                                  merging: .stored(.umbrella)))
            model.openHandOver(targetText: "")
            kept = model
            root.env.navigation.present(.watchmanGoal(model), in: .workbench)
        } after: {
            XCTAssertNotNil(kept?.form, "the form stays open")
        }
    }

    /// Final review F2/F3: the session's screen is on the detail, the host's start sheet hands that session over and
    /// draws the goal over itself (`HandOverKeptSheet`). The screen's own goal watch leaves the start sheet on the
    /// host, and a fold keeps the start sheet, the nested goal over it and what is typed into the goal.
    func testFoldKeepsGoalNestedInStartSheet() async throws {
        var navigation: AppNavigation?
        try await assertFoldKeepsText(in: .workbench, open: { root, host in
            let env = root.env
            navigation = env.navigation
            env.navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(10)]
            try await DuoLayoutTests.turn(host, "the session's screen") {
                Self.deepest(host) == 3
            }
            let request = StartSessionRequest(workbenchID: DemoSeed.acmeID, target: nil, fixed: false, opens: .workbench)
            env.navigation.present(.startSession(request), in: .workbench)
            env.sessionStarts.startSheetHandOvers[.workbench] = 10
            let model = env.watchmanSessions.model(sessionID: 10)
            model.receive(agent: .claudeCode)
            model.receive(record: WatchmanSession(sessionID: 10, targetID: 430, armed: false, since: nil, goal: nil,
                                                  merging: .stored(.umbrella)))
            model.openHandOver(targetText: "")
            try await DuoLayoutTests.turn(host, "the goal over the start sheet") { Self.presented(host).count == 2 }
            guard case .startSession? = env.navigation.sheet[.workbench] else {
                return XCTFail("the session's screen left the start sheet on the host")
            }
        }, after: {
            guard case .startSession? = navigation?.sheet[.workbench] else { return XCTFail("still the start sheet after the fold") }
        })
    }

    /// The goal watch steps aside only for the start sheet that hands over this very session (final review F2).
    func testOnlyTheHandingOverStartSheetKeepsTheGoalOff() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let env = root.env
        XCTAssertFalse(SessionScreenContent.startSheetHandsOver(10, on: .workbench, env: env), "no start sheet")
        let request = StartSessionRequest(workbenchID: DemoSeed.acmeID, target: nil, fixed: false, opens: .workbench)
        env.navigation.present(.startSession(request), in: .workbench)
        XCTAssertFalse(SessionScreenContent.startSheetHandsOver(10, on: .workbench, env: env), "a start sheet handing over none")
        env.sessionStarts.startSheetHandOvers[.workbench] = 11
        XCTAssertFalse(SessionScreenContent.startSheetHandsOver(10, on: .workbench, env: env), "another session's hand-over")
        env.sessionStarts.startSheetHandOvers[.workbench] = 10
        XCTAssertTrue(SessionScreenContent.startSheetHandsOver(10, on: .workbench, env: env))
        XCTAssertFalse(SessionScreenContent.startSheetHandsOver(10, on: .inbox, env: env), "another tab's host")
    }

    /// A comment on a review ask's paragraph.
    func testFoldKeepsReviewCommentSheetText() async throws {
        try await assertFoldKeepsText(in: .workbench) { root, host in
            root.env.navigation.workbenchPath = [DuoLayoutTests.acme, .ask(AskRoute(id: 110))]
            try await DuoLayoutTests.turn(host, "a paragraph takes Comment") { Self.perform(AskText.comment, in: host.window) }
        }
    }

    /// The Inbox's Tune chat. The demo has no hub to chat with, so the sheet shows the gate's notice in place of
    /// the composer: the draft is typed into the session's composer model, which the host's `TabSheet` carries.
    func testFoldKeepsTuneChatSheetText() async throws {
        let (root, host) = try await hosted(RootTabView())
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.tab = .inbox
        let chat = root.env.proposalChat { $0.tuneSession(folderID: 7, deviceID: nil) }
        chat.session.composer.draft = Self.typed
        navigation.present(.tuneChat(chat), in: .inbox)
        try await DuoLayoutTests.turn(host, "the Tune sheet is up") {
            Self.presented(host).contains { HostedStack.accessibilityLabels(in: $0.view).contains(TuneText.title) }
        }
        let shown = try XCTUnwrap(navigation.sheet[.inbox]?.id)
        host.resize(to: DuoLayoutTests.inner)
        try await DuoLayoutTests.turn(host, "the Tune sheet after the fold") {
            navigation.columnMode == .columns
                && Self.presented(host).contains { HostedStack.accessibilityLabels(in: $0.view).contains(TuneText.title) }
        }
        XCTAssertEqual(navigation.sheet[.inbox]?.id, shown, "the same sheet on the tab's host")
        guard case let .tuneChat(kept) = navigation.sheet[.inbox] else { return XCTFail("the Tune sheet") }
        XCTAssertEqual(kept.session.composer.draft, Self.typed, "the typed text")
    }

    /// The agents list only shows: a fold closes it, and nothing is sent for it.
    func testFoldClosesDisplayOnlySheet() async throws {
        let (root, host) = try await hosted(RootTabView())
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.tab = .workbench
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(10)]
        try await DuoLayoutTests.turn(host, "the agents button takes the tap") { WorkbenchHostedDemo.activate(WorkchatAgentsText.title) }
        try await DuoLayoutTests.turn(host, "the agents sheet is up") { !Self.presented(host).isEmpty }
        // The session's chat asks its hub for the record again when the fold remounts it (a read): only that
        // may be queued by the fold, nothing the agents sheet would send.
        func sent() throws -> [ActionKind] {
            try root.env.store.pendingActions().map(\.action.kind).filter { $0 != .sessionChatRequest }
        }
        let queued = try sent()
        host.resize(to: DuoLayoutTests.inner)
        try await DuoLayoutTests.turn(host, "the sheet closed by the fold") {
            navigation.columnMode == .columns && Self.presented(host).isEmpty
        }
        XCTAssertTrue(navigation.sheet.isEmpty, "no sheet on any tab's host")
        XCTAssertEqual(try sent(), queued, "nothing sent")
    }

    // MARK: - Drafts

    /// The chat's typed text and its file pill survive a fold and a turn to portrait.
    func testFoldKeepsChatDraft() async throws {
        let shot = DuoLayoutTests.chatsShot(3)
        let (root, host) = try await hosted(ChatsTabView(shot: shot))
        defer { host.close() }
        root.env.navigation.chatsPath = [ChatRoute(id: 2)]
        try await DuoLayoutTests.turn(host, "the chat is open") { DuoLayoutTests.showsChat(host) }
        XCTAssertNil(shot.center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 2))
        let field = try XCTUnwrap(DuoLayoutTests.detailTop(host)?.view.flatMap(Self.editable), "the composer")
        Self.type(Self.typed, into: field)
        try await DuoLayoutTests.turn(host, "the draft kept") { shot.center.drafts.draft(2).text == Self.typed }
        for size in [DuoLayoutTests.inner, DuoLayoutTests.innerPortrait] {
            host.resize(to: size)
            try await DuoLayoutTests.turn(host, "the text and the pill at \(size)") {
                DuoLayoutTests.showsChat(host) && Self.texts(in: host.window).contains(Self.typed)
                    && HostedStack.accessibilityLabels(in: host.window).contains { $0.contains("notes.md") }
            }
        }
    }

    /// An ask's unsent answer survives a fold: the store keeps it and the new screen shows it.
    func testFoldKeepsAskDraft() async throws {
        let (root, host) = try await hosted(Self.workbenchTab())
        defer { host.close() }
        root.env.navigation.tab = .workbench
        root.env.navigation.workbenchPath = [DuoLayoutTests.acme, .ask(AskRoute(id: 109))]
        var field: UIView?
        try await DuoLayoutTests.turn(host, "the ask's first field") {
            field = DuoLayoutTests.detailTop(host)?.view.flatMap(Self.editable)
            return field != nil
        }
        Self.type(Self.typed, into: try XCTUnwrap(field))
        let drafts = root.env.askDrafts
        let typedIn = { (draft: AskDraft) in draft.note == Self.typed || draft.picks.values.contains { $0.other == Self.typed } }
        try await DuoLayoutTests.turn(host, "the draft kept") { typedIn(drafts.draft(for: 109)) }
        host.resize(to: DuoLayoutTests.inner)
        try await DuoLayoutTests.turn(host, "the typed answer on the new screen") {
            root.env.navigation.columnMode == .columns && Self.texts(in: host.window).contains(Self.typed)
        }
        XCTAssertTrue(typedIn(drafts.draft(for: 109)))
    }

    /// Send tapped, then a fold before the answer is queued: one send, and the new screen's Send is off.
    func testFoldDuringAskSendSendsOnce() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let env = root.env
        let gate = SendGate()
        defer { gate.open() }
        let answerer = AskAnswerer(drafts: env.askDrafts, enqueue: { @MainActor _, _, id in
            gate.sends += 1
            await withCheckedContinuation { gate.waiting.append($0) }
            return id
        }, remove: { _ in })
        env.askDrafts.update(109) { $0.picks["wording"] = AskQuestionPick(labels: ["Archive Now"]) }
        let view = TabColumns(tab: .workbench, hasDetail: true) {
            Text("The list")
        } detail: {
            NavigationStack {
                AskView(replica: env.workbenchReplica, drafts: env.askDrafts, answerer: answerer, askID: 109)
            }
        }
        .measuresColumnMode()
        let host = HostedStack(view, env: env, linking: root.linking, size: DuoLayoutTests.phone)
        defer { host.close() }
        try await DuoLayoutTests.turn(host, "Send takes the tap") {
            Self.isEnabled(AskText.send, in: host) && WorkbenchHostedDemo.activate(AskText.send)
        }
        try await DuoLayoutTests.turn(host, "the answer on its way") { gate.sends == 1 && answerer.isSending(109) }
        host.resize(to: DuoLayoutTests.inner)
        try await DuoLayoutTests.turn(host, "the new screen's Send is off") {
            env.navigation.columnMode == .columns && Self.isDisabled(AskText.send, in: host)
                && !WorkbenchHostedDemo.elements(labelled: AskText.send, in: host.window).isEmpty
        }
        _ = WorkbenchHostedDemo.activate(AskText.send)
        gate.open()
        _ = host.pump { !answerer.isSending(109) }
        XCTAssertEqual(gate.sends, 1, "one answer sent")
    }

    // MARK: - Recorder

    /// The recorder's cover stays up through a fold and a turn to portrait.
    func testFoldKeepsRecorder() async throws {
        let engine = FakeAudioEngine()
        let root = try await WorkbenchHostedDemo.root(self) { uploader in
            PhoneRecorderController(uploader: uploader, engine: engine, notificationCenter: NotificationCenter(), tickInterval: nil)
        }
        let host = HostedStack(RootTabView(), env: root.env, linking: root.linking, size: DuoLayoutTests.phone)
        defer { host.close() }
        let recorder = root.env.recorder
        await recorder.recordVoiceNote()
        defer { recorder.close() }
        try await DuoLayoutTests.turn(host, "the recorder is up") { recorder.isPresented && !Self.presented(host).isEmpty }
        let cover = Self.presented(host).first
        for size in [DuoLayoutTests.inner, DuoLayoutTests.innerPortrait] {
            host.resize(to: size)
            _ = host.pump { false }
            XCTAssertTrue(root.env.recorder.isPresented, "\(size)")
            XCTAssertTrue(Self.presented(host).first === cover, "the same cover at \(size)")
        }
    }

    // MARK: - Local pushes

    /// An ask a session pushed itself stays on top through a fold to two columns and a turn to the overlay.
    func testFoldKeepsLocalPush() async throws {
        let (root, host) = try await hosted(Self.workbenchTab())
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.tab = .workbench
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(11)]
        try await DuoLayoutTests.turn(host, "session 11 with its ask card") {
            HostedStack.accessibilityLabels(in: host.window).contains("Open")
        }
        try await DuoLayoutTests.turn(host, "Open takes the tap") { WorkbenchHostedDemo.activate("Open") }
        try await DuoLayoutTests.turn(host, "the ask pushed") { Self.topShows(ScreenID.ask, host) }
        for size in [DuoLayoutTests.landscape, DuoLayoutTests.portrait] {
            host.resize(to: size)
            try await DuoLayoutTests.turn(host, "the ask still on top at \(size)") {
                navigation.columnMode == ColumnMode(width: size.width) && Self.topShows(ScreenID.ask, host)
            }
            XCTAssertEqual(navigation.workbenchPath, [DuoLayoutTests.acme, DuoLayoutTests.session(11)], "a local push at \(size)")
        }
    }

    // MARK: - Board filter over rotations

    /// A chip picked in two columns, after a turn from the overlay, is the one Show list shows back in the overlay.
    func testOverlayBoardChipAfterRotations() async throws {
        let (root, host) = try await hosted(Self.workbenchTab(), size: DuoLayoutTests.portrait)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.tab = .workbench
        navigation.workbenchPath = [DuoLayoutTests.acme]
        try await DuoLayoutTests.turn(host, "acme with its segments") { DuoLayoutTests.segments(host) != nil }
        try await DuoLayoutTests.pick(host, segment: "Board")
        try await DuoLayoutTests.pick(host, chip: "All")
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.target(434)]
        try await DuoLayoutTests.turn(host, "the target alone, Show list on it") {
            HostedStack.accessibilityLabels(in: host.window).contains("Show list")
        }
        host.resize(to: DuoLayoutTests.landscape)
        try await DuoLayoutTests.turn(host, "two columns with the board") {
            DuoLayoutTests.columns(host, list: 2, detail: 2) && DuoLayoutTests.chipSelected(host, "All")
        }
        try await DuoLayoutTests.pick(host, chip: "Done")
        host.resize(to: DuoLayoutTests.portrait)
        try await DuoLayoutTests.turn(host, "the overlay's Show list") {
            HostedStack.accessibilityLabels(in: host.window).contains("Show list")
        }
        DuoLayoutTests.tapBarButton("Show list", in: host)
        try await DuoLayoutTests.turn(host, "the list over the target") { navigation.listOverlay.contains(.workbench) }
        _ = host.pump { DuoLayoutTests.chipSelected(host, "Done") }
        XCTAssertTrue(DuoLayoutTests.chipSelected(host, "Done"), "the chip picked in two columns")
        XCTAssertFalse(DuoLayoutTests.chipSelected(host, "All"))
    }

    // MARK: - A sheet goes with its opener

    /// An alert tap over New session in one stack opens the session in place of the list that opened the sheet: the
    /// sheet goes with its opener, and no push is left (review I1).
    func testAlertTapClosesTheTabSheet() async throws {
        let (navigation, host) = try await alertTapOverNewSession(at: DuoLayoutTests.phone)
        defer { host.close() }
        XCTAssertEqual(navigation.workbenchPath, [DuoLayoutTests.session(11)])
        XCTAssertNil(navigation.sheet[.workbench], "the sheet went with its opener")
        try await DuoLayoutTests.turn(host, "nothing presented") { Self.presented(host).isEmpty }
        XCTAssertTrue(navigation.localPushes.isEmpty, "no push left")
    }

    /// In two columns the alert's session opens in the detail and the list that opened the sheet stays: so does the
    /// sheet, as a fold keeps it.
    func testAlertTapInColumnsKeepsTheListsSheet() async throws {
        let (navigation, host) = try await alertTapOverNewSession(at: DuoLayoutTests.inner)
        defer { host.close() }
        XCTAssertEqual(navigation.workbenchPath, [DuoLayoutTests.acme, DuoLayoutTests.session(11)])
        XCTAssertNotNil(navigation.sheet[.workbench], "the opener stands")
        XCTAssertTrue(navigation.localPushes.isEmpty, "no push left")
    }

    /// The Sessions list of Acme at `size`, its New session sheet up, then an alert tap for session 11.
    private func alertTapOverNewSession(at size: CGSize) async throws -> (AppNavigation, HostedStack) {
        let (root, host) = try await hosted(RootTabView(), size: size)
        let navigation = root.env.navigation
        navigation.tab = .workbench
        navigation.workbenchSegments[DemoSeed.acmeID] = .sessions
        navigation.workbenchPath = [DuoLayoutTests.acme]
        try await DuoLayoutTests.turn(host, "\(size): the Sessions list") { Self.shows("New session", in: host) }
        DuoLayoutTests.tapBarButton("New session", in: host)
        try await DuoLayoutTests.turn(host, "\(size): New session is up") {
            navigation.sheet[.workbench] != nil && !Self.presented(host).isEmpty
        }
        navigation.show(.session(hubID: try XCTUnwrap(root.env.activeHubID), sessionID: 11))
        return (navigation, host)
    }

    /// The Inbox back at its root (another hub's Inbox) closes Run Now's form: its card went.
    func testInboxResetClosesRunNowSheet() async throws {
        let navigation = try await openRunNowSheet { env in env.navigation.resetInbox() }
        XCTAssertTrue(navigation.inboxPath.isEmpty)
    }

    /// The card leaving the feed closes its Run Now form, though the path still shows the card's place.
    func testCardLeavingTheFeedClosesItsSheet() async throws {
        _ = try await openRunNowSheet { env in
            var feed = try XCTUnwrap(env.inbox.feed)
            feed.cards.removeAll { $0.id == DemoSeed.Inbox.roundup }
            env.inbox.apply(feed)
        }
    }

    /// Opens Run Now's form over the roundup card, runs `change`, and waits for the form to close.
    private func openRunNowSheet(_ change: (AppEnvironment) throws -> Void, line: UInt = #line) async throws -> AppNavigation {
        let (root, host) = try await hosted(RootTabView())
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.tab = .inbox
        try await Self.openRunNow(root.env, host, test: self)
        try await DuoLayoutTests.turn(host, "Run Now's form is up", line: line) {
            navigation.sheet[.inbox] != nil && Self.presented(host).last?.view.flatMap(Self.editable) != nil
        }
        try change(root.env)
        try await DuoLayoutTests.turn(host, "the form closed", line: line) {
            navigation.sheet[.inbox] == nil && Self.presented(host).isEmpty
        }
        return navigation
    }

    // MARK: - Local pushes per screen

    /// Session 10, its target pushed over it, and the target's session 10 opened from its row as a finger does: each
    /// screen keys its own pushes by its place (codex blocker), so the inner session does not find the outer one's
    /// target push and present it too, and backing out is bounded. The row goes through the real `RouteLink`, so a
    /// place the push leaves out shows here, not only in the keys. SwiftUI keeps a screen pushed by
    /// `navigationDestination(item:)` above the path's screens, so the inner session lands under the target.
    func testSameSessionTwiceKeepsItsOwnPushes() async throws {
        let (root, host) = try await hosted(Self.workbenchTab())
        defer { host.close() }
        let navigation = root.env.navigation
        await root.env.deviceSettings.setTypingRequested(true)
        navigation.tab = .workbench
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(10)]
        let outer = LocalPushKey(tab: .workbench, slot: "workchat-10-target", scope: "d0")
        try await assertSameSessionTwice(
            host, navigation, outer: outer, depth: 3,
            path: { navigation.workbenchPath.count }, popSession: { navigation.workbenchPath.removeLast() }
        )
    }

    /// The same on the Inbox: its screens above the first carry their place too (`InboxPathSlot`).
    func testSameSessionTwiceOnTheInboxKeepsItsOwnPushes() async throws {
        let (root, host) = try await hosted(RootTabView())
        defer { host.close() }
        let navigation = root.env.navigation
        await root.env.deviceSettings.setTypingRequested(true)
        navigation.tab = .inbox
        navigation.inboxPath = NavigationPath([SessionRoute(id: 10)])
        let outer = LocalPushKey(tab: .inbox, slot: "workchat-10-target", scope: "")
        try await assertSameSessionTwice(
            host, navigation, outer: outer, depth: 2,
            path: { navigation.inboxPath.count }, popSession: { navigation.inboxPath.removeLast() }
        )
    }

    /// From session 10 shown `depth` deep: its target pushed under `outer` (the key the session's "Open board target"
    /// sets), the target's session 10 row tapped; then back out one screen at a time, `popSession` taking the inner
    /// session off the path.
    private func assertSameSessionTwice(
        _ host: HostedStack,
        _ navigation: AppNavigation,
        outer: LocalPushKey,
        depth: Int,
        line: UInt = #line,
        path: () -> Int,
        popSession: () -> Void
    ) async throws {
        try await DuoLayoutTests.turn(host, "session 10", line: line) { Self.deepest(host) == depth }
        XCTAssertFalse(Self.shows(Self.targetSessions, in: host), line: line)
        let onPath = path()
        navigation.setLocalPush(BoardTargetRoute(id: 430), for: outer)
        try await DuoLayoutTests.turn(host, "the target over the session", line: line) {
            Self.deepest(host) == depth + 1 && Self.shows(Self.targetSessions, in: host)
        }
        try await DuoLayoutTests.turn(host, "the target's session row takes the tap", line: line) {
            Self.activate(host) { label, _ in label.hasPrefix("Session report, ") && label.contains("#430 · ") }
        }
        try await DuoLayoutTests.turn(host, "session 10 again on the path", line: line) {
            path() == onPath + 1 && Self.deepest(host) >= depth + 2
        }
        _ = host.pump { false }
        XCTAssertEqual(Self.deepest(host), depth + 2, "the inner session presented nothing of the outer one's", line: line)
        XCTAssertEqual(Set(navigation.localPushes.keys), [outer], line: line)
        navigation.clearLocalPush(outer)
        try await DuoLayoutTests.turn(host, "the target gone, the inner session on top", line: line) {
            Self.deepest(host) == depth + 1 && !Self.shows(Self.targetSessions, in: host)
        }
        _ = host.pump { false }
        XCTAssertEqual(Self.deepest(host), depth + 1, "the inner session pushes nothing once the outer one's push went", line: line)
        popSession()
        try await DuoLayoutTests.turn(host, "back on the session", line: line) { Self.deepest(host) == depth }
        XCTAssertTrue(navigation.localPushes.isEmpty, line: line)
    }

    /// Target 430's "Sessions on it" header: on screen while the target is on top.
    private static let targetSessions = "Sessions on it, 1"

    /// In two columns Back in the list drops the workbench and keeps the session on the right (spec §2): the
    /// session's own push stays with it (codex major).
    func testBackInTheListKeepsTheDetailsPushes() async throws {
        let (root, host) = try await hosted(Self.workbenchTab(), size: DuoLayoutTests.inner)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.tab = .workbench
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(11)]
        try await DuoLayoutTests.turn(host, "Open takes the tap") { WorkbenchHostedDemo.activate("Open") }
        try await DuoLayoutTests.turn(host, "the ask pushed") { Self.topShows(ScreenID.ask, host) }
        let pushed = Set(navigation.localPushes.keys)
        XCTAssertFalse(pushed.isEmpty)
        navigation.workbenchListPath = []
        XCTAssertEqual(navigation.workbenchPath, [DuoLayoutTests.session(11)])
        XCTAssertEqual(Set(navigation.localPushes.keys), pushed, "the session's push stays")
        _ = host.pump { false }
        XCTAssertTrue(Self.topShows(ScreenID.ask, host), "the ask still over the session")
    }

    /// Which paths a push or a sheet stands on, and the places the Workbench's stacks give their screens.
    func testAPushStandsWhileItsScreensDo() {
        let acme = DuoLayoutTests.acme, notes = WorkbenchScreen.workbench(WorkbenchRoute(id: DemoSeed.notesID))
        let session = DuoLayoutTests.session(11), target = DuoLayoutTests.target(434)
        XCTAssertTrue(AppNavigation.stands([acme, session], in: [session]), "Back in the list")
        XCTAssertTrue(AppNavigation.stands([acme, session], in: [acme, session, target]))
        XCTAssertFalse(AppNavigation.stands([acme, session], in: [acme]))
        XCTAssertFalse(AppNavigation.stands([acme, session], in: [notes, session]))
        XCTAssertFalse(AppNavigation.stands([acme, session], in: [acme, target]))
        XCTAssertTrue(AppNavigation.stands([acme], in: [acme, session]))
        XCTAssertFalse(AppNavigation.stands([acme], in: [session]), "the workbench's own push goes with it")
        XCTAssertFalse(AppNavigation.stands([acme], in: [notes]))
        XCTAssertTrue(AppNavigation.stands([], in: [notes]))
        XCTAssertEqual(WorkbenchPathSlot.slots([acme, session, session]).map(\.depth), [0, 0, 1])
        XCTAssertEqual(WorkbenchPathSlot.slots([session, session]).map(\.depth), [0, 1], "the same places without the workbench")
        XCTAssertNotEqual(LocalPushKey(tab: .workbench, slot: "workchat-11-target", scope: "d0"),
                          LocalPushKey(tab: .workbench, slot: "workchat-11-target", scope: "d1"))
    }

    // MARK: - Drafts on the Workbench

    /// A workchat's typed text survives a fold: the navigation keeps the draft, the new composer shows it.
    func testFoldKeepsWorkchatDraft() async throws {
        let navigation = try await assertFoldKeepsTypedText(on: [DuoLayoutTests.acme, DuoLayoutTests.session(10)])
        XCTAssertEqual(navigation.workchatDraft(10).typedText, Self.typed)
    }

    /// A target's unsent comment survives a fold.
    func testFoldKeepsTargetCommentDraft() async throws {
        let navigation = try await assertFoldKeepsTypedText(on: [DuoLayoutTests.acme, DuoLayoutTests.target(434)])
        XCTAssertEqual(navigation.commentDrafts[434]?.comment.text, Self.typed)
    }

    /// A reply started on a target, folded, then sent: it goes as a reply to that comment, not as a new one (the
    /// thread it answers is kept with the text).
    func testFoldKeepsTheReplyTarget() async throws {
        let (root, host) = try await hosted(Self.workbenchTab())
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.tab = .workbench
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.target(415)]
        try await DuoLayoutTests.turn(host, "Reply takes the tap") {
            Self.activate(host) { label, _ in label.hasPrefix("Reply to ") }
        }
        var field: UIView?
        try await DuoLayoutTests.turn(host, "the reply's field") {
            field = DuoLayoutTests.detailTop(host)?.view.flatMap(Self.editable)
            return field != nil && Self.shows("Send reply", in: host)
        }
        Self.type(Self.typed, into: try XCTUnwrap(field))
        host.resize(to: DuoLayoutTests.inner)
        try await DuoLayoutTests.turn(host, "Send reply after the fold") {
            navigation.columnMode == .columns && Self.isEnabled("Send reply", in: host)
        }
        _ = host.pump { false }
        try await DuoLayoutTests.turn(host, "Send reply takes the tap") { WorkbenchHostedDemo.activate("Send reply") }
        var sent: PendingAction?
        try await DuoLayoutTests.turn(host, "the reply in the outbox") {
            sent = try? root.env.store.pendingActions().last { [.boardCommentAdd, .boardCommentReply].contains($0.action.kind) }
            return sent != nil
        }
        XCTAssertEqual(sent?.action.kind, .boardCommentReply)
        XCTAssertEqual(sent?.entityRecordName, "workbench_comment-80")
        try await DuoLayoutTests.turn(host, "the text and the reply leave together") { navigation.commentDrafts[415] == nil }
    }

    /// An image line the Mac applied while its chat was not on screen: the kept draft settles when the chat comes
    /// back, so Send is not left off waiting for a change that came before it (codex major).
    func testAnImageLineSettledWhileTheChatWasGoneFreesSend() async throws {
        let (root, host) = try await hosted(Self.workbenchTab())
        defer { host.close() }
        let navigation = root.env.navigation
        await root.env.deviceSettings.setTypingRequested(true)
        navigation.tab = .workbench
        navigation.workbenchPath = [DuoLayoutTests.acme]
        let staging = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: staging) }
        let images = StagedImages(
            workbenchID: DemoSeed.acmeID, hubID: "hub", deviceID: { "device-1" }, uploader: AppliedUploads(), staging: staging)
        let draft = navigation.workchatDraft(10)
        draft.attach(images)
        draft.text = Self.typed
        images.add(.camera(try Self.png()))
        await images.settled()
        try await draft.send(sessionID: 10, through: root.env.sessionInputs)
        let id = try XCTUnwrap(draft.sentID, "the image line went")
        var echo = try XCTUnwrap(root.env.store.pendingActions().first { $0.id == id }).action
        echo.status = .applied
        echo.result = ["delivery": .string("submitted")]
        root.env.sessionInputs.receiveApplied(echo)
        // Whatever else the line brings (the outbox's own echo, the replica) lands while the chat is still gone.
        _ = host.pump { false }
        XCTAssertNotNil(root.env.sessionInputs.lineDeliveries[id], "the Mac's answer is in")
        XCTAssertTrue(draft.isWaiting, "nothing settles it while the chat is gone")
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(10)]
        try await DuoLayoutTests.turn(host, "the draft settles on return") { !draft.isWaiting }
        XCTAssertEqual(draft.text, "", "the sent text left the composer")
    }

    /// Tune Inbox outlives the Inbox going back to its root (another hub's Inbox): its chat is not a card's.
    func testInboxResetKeepsTuneInbox() async throws {
        let (root, host) = try await hosted(RootTabView())
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.tab = .inbox
        let chat = root.env.proposalChat { $0.tuneSession(folderID: 7, deviceID: nil) }
        navigation.present(.tuneChat(chat), in: .inbox)
        try await DuoLayoutTests.turn(host, "the Tune sheet is up") {
            Self.presented(host).contains { HostedStack.accessibilityLabels(in: $0.view).contains(TuneText.title) }
        }
        let shown = try XCTUnwrap(navigation.sheet[.inbox]?.id)
        navigation.resetInbox()
        _ = host.pump { false }
        XCTAssertEqual(navigation.sheet[.inbox]?.id, shown, "Tune stays on the tab's host")
        XCTAssertTrue(Self.presented(host).contains { HostedStack.accessibilityLabels(in: $0.view).contains(TuneText.title) })
        navigation.inboxPath = NavigationPath([InboxRoute.card(DemoSeed.Inbox.roundup)])
        _ = host.pump { false }
        XCTAssertEqual(navigation.sheet[.inbox]?.id, shown, "and a push on the new root keeps it")
    }

    /// Types into the first field of the screen on top of `path` at 402, folds to 951: the new screen shows the text.
    private func assertFoldKeepsTypedText(on path: [WorkbenchScreen], line: UInt = #line) async throws -> AppNavigation {
        let (root, host) = try await hosted(Self.workbenchTab())
        defer { host.close() }
        let navigation = root.env.navigation
        await root.env.deviceSettings.setTypingRequested(true)
        navigation.tab = .workbench
        navigation.workbenchPath = path
        var field: UIView?
        try await DuoLayoutTests.turn(host, "the screen's field", line: line) {
            field = DuoLayoutTests.detailTop(host)?.view.flatMap(Self.editable)
            return field != nil
        }
        Self.type(Self.typed, into: try XCTUnwrap(field, line: line))
        try await DuoLayoutTests.turn(host, "the text typed", line: line) { Self.texts(in: host.window).contains(Self.typed) }
        host.resize(to: DuoLayoutTests.inner)
        try await DuoLayoutTests.turn(host, "two columns", line: line) {
            navigation.columnMode == .columns && Self.texts(in: host.window).contains(Self.typed)
        }
        _ = host.pump { false }
        XCTAssertTrue(Self.texts(in: host.window).contains(Self.typed), "the typed text after the fold", line: line)
        return navigation
    }

    // MARK: - Helpers

    private static let textField = StartFormField(key: "note", label: "Note", type: .text, options: [], defaultValue: nil, required: false)
    private static let textFieldJSON = #"[{"key":"note","label":"Note","type":"text","required":false}]"#

    /// The Workbench tab alone, measured as `RootTabView` measures it.
    private static func workbenchTab() -> some View {
        WorkbenchListView().measuresColumnMode().environment(\.inlineWorkbenchSwitcher, true)
    }

    /// Opens a sheet on `tab` over the app at 402 × 874, types into its first field, folds to 951 × 669: the sheet is
    /// still up on the tab's host with the text in its field.
    private func assertFoldKeepsText(
        in tab: AppTab,
        prefilled: String = "",
        line: UInt = #line,
        open: (AppRoot, HostedStack) async throws -> Void,
        after: () -> Void = {}
    ) async throws {
        let (root, host) = try await hosted(RootTabView())
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.tab = tab
        try await open(root, host)
        var field: UIView?
        try await DuoLayoutTests.turn(host, "the sheet with a field", line: line) {
            field = Self.presented(host).last?.view.flatMap(Self.editable)
            return field != nil && navigation.sheet[tab] != nil
        }
        let shown = try XCTUnwrap(navigation.sheet[tab]?.id, line: line)
        let sheet = Self.presented(host).last
        Self.type(Self.typed, into: try XCTUnwrap(field, line: line))
        host.resize(to: DuoLayoutTests.inner)
        try await DuoLayoutTests.turn(host, "two columns under a sheet at rest", line: line) {
            navigation.columnMode == .columns && Self.presented(host).last.map { $0.transitionCoordinator == nil && $0.view.window != nil } == true
        }
        // The fold's rebuild settles first: the text is read off the sheet shown after it, not one on its way out.
        _ = host.pump { false }
        let live = try XCTUnwrap(Self.presented(host).last, "a sheet after the fold", line: line)
        XCTAssertTrue(live === sheet, "the same sheet controller", line: line)
        XCTAssertTrue(Self.texts(in: live.view).contains(prefilled + Self.typed), "the typed text on the sheet after the fold", line: line)
        XCTAssertEqual(navigation.sheet[tab]?.id, shown, "the same sheet on the tab's host", line: line)
        // Before the window closes: closing it dismisses the sheet as a swipe does.
        after()
    }

    /// The roundup card with a text field on its start form, opened, and Run Now tapped in its menu as a finger does.
    static func openRunNow(_ env: AppEnvironment, _ host: HostedStack, test: XCTestCase) async throws {
        _ = try await DuoLayoutTests.firstCard(env, test: test)
        var feed = try XCTUnwrap(env.inbox.feed)
        let index = try XCTUnwrap(feed.cards.firstIndex { $0.id == DemoSeed.Inbox.roundup })
        feed.cards[index].automation?.inputs = try RawJSON(data: Data(textFieldJSON.utf8))
        env.inbox.apply(feed)
        env.navigation.inboxPath = NavigationPath([InboxRoute.card(DemoSeed.Inbox.roundup)])
        try await DuoLayoutTests.turn(host, "the card's menu opens") { WorkbenchHostedDemo.activate(InboxPhoneText.more) }
        try await DuoLayoutTests.turn(host, "the menu's Run Now") { shows(InboxText.runNow, in: host) }
        try await DuoLayoutTests.turn(host, "Run Now takes the tap") { WorkbenchHostedDemo.activate(InboxText.runNow) }
    }

    /// The deepest stack on screen, in screens.
    static func deepest(_ host: HostedStack) -> Int {
        var queue = host.window.rootViewController.map { [$0] } ?? []
        var depth = 0
        while !queue.isEmpty {
            let controller = queue.removeFirst()
            if let stack = controller as? UINavigationController, stack.view.window != nil {
                depth = max(depth, stack.viewControllers.count)
            }
            queue += controller.children
        }
        return depth
    }

    /// The controllers presented over the window, the first presented by its root.
    static func presented(_ host: HostedStack) -> [UIViewController] {
        var chain: [UIViewController] = []
        var next = host.window.rootViewController?.presentedViewController
        while let controller = next, !controller.isBeingDismissed {
            chain.append(controller)
            next = controller.presentedViewController
        }
        return chain
    }

    /// The first text input one can type into under `view`, depth first.
    static func editable(_ view: UIView) -> UIView? {
        if view.isHidden || view.window == nil { return nil }
        if let field = view as? UITextField, field.isEnabled { return field }
        if let text = view as? UITextView, text.isEditable { return text }
        for subview in view.subviews { if let found = editable(subview) { return found } }
        return nil
    }

    /// Every text input's text under `view`.
    static func texts(in view: UIView?) -> [String] {
        guard let view else { return [] }
        var found: [String] = []
        if let field = view as? UITextField { found.append(field.text ?? "") }
        if let text = view as? UITextView { found.append(text.text ?? "") }
        return found + view.subviews.flatMap { texts(in: $0) }
    }

    /// Types `text` as the keyboard would.
    static func type(_ text: String, into field: UIView) {
        _ = field.becomeFirstResponder()
        (field as? UIKeyInput)?.insertText(text)
    }

    /// Runs the accessibility action named `name` of the first element that has one.
    static func perform(_ name: String, in root: NSObject) -> Bool {
        var seen = Set<ObjectIdentifier>()
        func walk(_ element: NSObject) -> Bool {
            guard seen.insert(ObjectIdentifier(element)).inserted else { return false }
            if let action = element.accessibilityCustomActions?.first(where: { $0.name == name }) {
                if let handler = action.actionHandler { return handler(action) }
            }
            if let elements = element.accessibilityElements {
                return elements.compactMap { $0 as? NSObject }.contains(where: walk)
            }
            let count = element.accessibilityElementCount()
            if count != NSNotFound, count > 0,
               (0..<count).compactMap({ element.accessibilityElement(at: $0) as? NSObject }).contains(where: walk) {
                return true
            }
            return (element as? UIView)?.subviews.contains(where: walk) ?? false
        }
        return walk(root)
    }

    /// A 4 × 4 PNG.
    static func png() throws -> Data {
        let image = UIGraphicsImageRenderer(size: CGSize(width: 4, height: 4)).image { context in
            UIColor.red.setFill()
            context.fill(CGRect(x: 0, y: 0, width: 4, height: 4))
        }
        return try XCTUnwrap(image.pngData())
    }

    /// Activates the first element in the window whose label and traits match: whether one took it.
    static func activate(_ host: HostedStack, where match: (String, UIAccessibilityTraits) -> Bool) -> Bool {
        var seen = Set<ObjectIdentifier>()
        var visited: [NSObject] = []
        func walk(_ element: NSObject) -> Bool {
            guard seen.insert(ObjectIdentifier(element)).inserted else { return false }
            visited.append(element)
            if let label = element.accessibilityLabel, match(label, element.accessibilityTraits), element.accessibilityActivate() {
                return true
            }
            if let elements = element.accessibilityElements {
                return elements.compactMap { $0 as? NSObject }.contains(where: walk)
            }
            let count = element.accessibilityElementCount()
            if count != NSNotFound, count > 0,
               (0..<count).compactMap({ element.accessibilityElement(at: $0) as? NSObject }).contains(where: walk) {
                return true
            }
            return (element as? UIView)?.subviews.contains(where: walk) ?? false
        }
        let took = walk(host.window)
        withExtendedLifetime(visited) {}
        return took
    }

    /// Whether an element labelled `label` is on screen.
    static func shows(_ label: String, in host: HostedStack) -> Bool {
        !WorkbenchHostedDemo.elements(labelled: label, in: host.window).isEmpty
    }

    /// Whether the element labelled `label` is there and takes a tap.
    static func isEnabled(_ label: String, in host: HostedStack) -> Bool {
        WorkbenchHostedDemo.elements(labelled: label, in: host.window).contains { !$0.accessibilityTraits.contains(.notEnabled) }
    }

    /// Whether the element labelled `label` is there and takes no tap.
    static func isDisabled(_ label: String, in host: HostedStack) -> Bool {
        let found = WorkbenchHostedDemo.elements(labelled: label, in: host.window)
        return !found.isEmpty && found.allSatisfy { $0.accessibilityTraits.contains(.notEnabled) }
    }

    /// A shown stack's top screen carries `identifier`.
    static func topShows(_ identifier: String, _ host: HostedStack) -> Bool {
        var queue = host.window.rootViewController.map { [$0] } ?? []
        while !queue.isEmpty {
            let controller = queue.removeFirst()
            if let stack = controller as? UINavigationController, stack.viewControllers.count >= 2,
               stack.view.window != nil, !stack.view.isHidden, stack.transitionCoordinator == nil,
               let top = stack.topViewController?.viewIfLoaded,
               HostedStack.accessibilityIdentifiers(in: top).contains(identifier) {
                return true
            }
            queue += controller.children
        }
        return false
    }
}

/// Applies each upload at once.
@MainActor
private final class AppliedUploads: WorkbenchUploading {
    func upload(_ payload: WorkbenchUploadPayload, file: URL) async -> WorkbenchUploadPayload? {
        var echo = payload
        echo.status = .applied
        return echo
    }
}

/// A fake outbox for one ask answer: counts the sends and holds each until opened.
@MainActor
private final class SendGate {
    var sends = 0
    var waiting: [CheckedContinuation<Void, Never>] = []

    func open() {
        let held = waiting
        waiting = []
        held.forEach { $0.resume() }
    }
}
