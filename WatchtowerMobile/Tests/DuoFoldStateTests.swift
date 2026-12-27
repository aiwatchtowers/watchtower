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

    /// An Inbox card's Run now with a start form.
    func testFoldKeepsInboxCardStartFormSheetText() async throws {
        try await assertFoldKeepsText(in: .inbox) { root, _ in
            let env = root.env
            _ = try await DuoLayoutTests.firstCard(env, test: self)
            let card = try XCTUnwrap(env.inbox.feed?.cards.first { $0.id == DemoSeed.Inbox.roundup })
            env.navigation.inboxPath = NavigationPath([InboxRoute.card(card.id)])
            let model = InboxCardModel(card: card, platform: .phone, grants: .all, blocksReadable: InboxCardDocument.readable(card),
                                       now: Date(), hidden: env.inbox.hidden)
            let form = StartFormSheetModel(name: card.title, fields: [Self.textField])
            env.navigation.present(.startForm(form, .inboxCard(model, center: env.inbox, host: .mac)), in: .inbox)
        }
    }

    /// Correct… on a Watchman decision.
    func testFoldKeepsWatchmanCorrectionSheetText() async throws {
        try await assertFoldKeepsText(in: .workbench) { root, _ in
            root.env.navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(10)]
            let decision = WatchmanSession.Decision(
                itemID: 12, messageID: 9001, sessionID: 10, question: "Keep the v1 reader?", choice: "Keep it")
            let feedback = WatchmanFeedbackModel(link: .init(send: { _, _, _, _ in }, dismiss: { _ in }, sendError: { _ in "" },
                                                             undelivered: { "" }))
            root.env.navigation.present(.watchmanCorrection(WatchmanCorrectionRequest(decision: decision, feedback: feedback)),
                                        in: .workbench)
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
            model.receive(record: WatchmanSession(sessionID: 10, targetID: 430, armed: false, since: nil, goal: nil,
                                                  merging: .stored(.umbrella)))
            model.openHandOver(targetText: "")
            kept = model
            root.env.navigation.present(.watchmanGoal(model), in: .workbench)
        }
        XCTAssertNotNil(kept?.form, "the form stays open")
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

    // MARK: - Helpers

    private static let textField = StartFormField(key: "note", label: "Note", type: .text, options: [], defaultValue: nil, required: false)

    /// The Workbench tab alone, measured as `RootTabView` measures it.
    private static func workbenchTab() -> some View {
        WorkbenchListView().measuresColumnMode().environment(\.inlineWorkbenchSwitcher, true)
    }

    /// Opens a sheet on `tab` over the app at 402 × 874, types into its first field, folds to 951 × 669: the sheet is
    /// still up on the tab's host with the text in its field.
    private func assertFoldKeepsText(
        in tab: AppTab, line: UInt = #line, open: (AppRoot, HostedStack) async throws -> Void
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
        Self.type(Self.typed, into: try XCTUnwrap(field, line: line))
        host.resize(to: DuoLayoutTests.inner)
        try await DuoLayoutTests.turn(host, "the sheet and its text after the fold", line: line) {
            navigation.columnMode == .columns && Self.presented(host).contains { Self.texts(in: $0.view).contains(Self.typed) }
        }
        XCTAssertEqual(navigation.sheet[tab]?.id, shown, "the same sheet on the tab's host", line: line)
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
