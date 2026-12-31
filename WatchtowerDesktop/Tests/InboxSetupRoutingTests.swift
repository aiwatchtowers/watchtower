import AppKit
import ChatUI
import GRDB
import os
import SwiftUI
import WatchtowerChatText
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The app's one Inbox setup (spec 2026-12-30-inbox-setup-mac): when the Inbox
/// tab shows it, whose words it keeps, and what the quit waits for.
@MainActor
final class InboxSetupRoutingTests: XCTestCase {
    private let clock = TowerTestClock()
    private var pool: DatabasePool!
    private var path = ""

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
    }

    override func tearDown() {
        pool = nil
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Which screen

    /// Every way into the Inbox, from another tab and with the setup already
    /// on the screen. Only the menu and a bare link open the Inbox by itself.
    func testOnlyAPlainOpenShowsTheSetup() async {
        typealias Way = (name: String, shows: Bool, go: @MainActor (AppState) async -> Void)
        let line = BriefLine(
            title: "Answer Colleague A", reason: "", action: BriefAction(rawValue: "reply"),
            refKind: BriefRefKind(rawValue: "inbox_item"), refID: "1", link: "", detail: "", due: "", start: "")
        let ways: [Way] = [
            ("the menu", true, { $0.pickedDestination = .inbox }),
            ("the bare link", true, { $0.openNavLink(NavLink.url("inbox")) }),
            ("a link to an old screen", false, { $0.openNavLink(NavLink.url("briefings")) }),
            ("Home's Inbox link", false, { $0.openHomeLink(.inbox) }),
            ("Home's brief link", false, { $0.openHomeLink(.briefing(id: 1)) }),
            ("Home's Inbox ›", false, { $0.openInboxFromHome(.inbox) }),
            ("Home's N more", false, { $0.openInboxFromHome(.all) }),
            ("Home's Review", false, { $0.openInboxFromHome(.card("a1")) }),
            ("a route", false, { await $0.openInbox(.card(.output(1)))?.value }),
            ("a line of the brief", false, { await $0.openBriefLine(line)?.value }),
            ("the briefing", false, { await $0.navigateToBriefing(1)?.value }),
            ("the day", false, { await $0.navigateToDayPlan()?.value }),
            ("an idea", false, { await $0.navigateToIdea(1)?.value }),
            ("a thread", false, { await $0.navigateToTrack(1)?.value }),
            ("a built-in", false, { await $0.openBuiltinInInbox(automationID: 1, defaultFolder: "inbox")?.value }),
            ("an approval's notification", false, { NotificationDelegate.routeNavigation("agent_action", appState: $0) }),
            ("an automation's step", false, { $0.selectedDestination = .inbox })
        ]
        for way in ways {
            let fromTargets = AppState.isolated()
            fromTargets.selectedDestination = .targets
            await way.go(fromTargets)
            XCTAssertEqual(fromTargets.selectedDestination, .inbox, way.name)
            XCTAssertEqual(fromTargets.inboxSetup.showsSetup(Self.feed("new")), way.shows, "\(way.name), from Targets")

            let onSetup = AppState.isolated()
            onSetup.openInboxByItself()
            XCTAssertTrue(onSetup.inboxSetup.showsSetup(Self.feed("new")))
            await way.go(onSetup)
            XCTAssertEqual(onSetup.selectedDestination, .inbox, way.name)
            XCTAssertEqual(onSetup.inboxSetup.showsSetup(Self.feed("new")), way.shows, "\(way.name), over the setup")
        }
    }

    func testTheMenuStillOpensTheOtherTabs() {
        let app = AppState.isolated()
        app.pickedDestination = .targets
        XCTAssertEqual(app.selectedDestination, .targets)
        XCTAssertEqual(app.pickedDestination, .targets)
        XCTAssertFalse(app.inboxSetup.openedByItself)
    }

    func testNoSetupWithoutAFeed() {
        let app = AppState.isolated()
        app.openInboxByItself()
        XCTAssertFalse(app.inboxSetup.showsSetup(nil), "the state is not known")
        XCTAssertFalse(app.inboxSetup.showsSetup(Self.feed(nil)), "an older tower has no setup")
        XCTAssertTrue(app.inboxSetup.showsSetup(Self.feed("new")))
    }

    func testSetupShowsNothingWhenRulesOrSkipped() {
        let app = AppState.isolated()
        app.openInboxByItself()
        XCTAssertFalse(app.inboxSetup.showsSetup(Self.feed("rules")))
        XCTAssertFalse(app.inboxSetup.showsSetup(Self.feed("skipped")))
    }

    func testTheMarkEndsWithTheTab() async {
        let app = AppState.isolated()
        app.openInboxByItself()
        app.pickedDestination = .targets
        XCTAssertFalse(app.inboxSetup.openedByItself)
        await app.openInbox(.card(.output(1)))?.value
        XCTAssertFalse(app.inboxSetup.showsSetup(Self.feed("new")))
        app.pickedDestination = .inbox
        XCTAssertTrue(app.inboxSetup.showsSetup(Self.feed("new")))
    }

    // MARK: - One model

    func testTwoViewsShareOneModel() async {
        let app = AppState.isolated()
        let draft = HeldDraft()
        let model = model(SetupDaemon(), draft: draft)
        app.inboxSetup.attach(model)
        app.openInboxByItself()
        await model.load()
        app.inboxSetup.model?.words = "less of #release"
        app.inboxSetup.model?.setUp()
        await eventually { draft.gate.isHolding }

        app.pickedDestination = .targets
        app.pickedDestination = .inbox
        XCTAssertTrue(app.inboxSetup.model === model)
        XCTAssertEqual(app.inboxSetup.model?.words, "less of #release")
        XCTAssertEqual(app.inboxSetup.model?.screen, .drafting, "leaving the tab ends nothing")
        draft.gate.release()
        await eventually { app.inboxSetup.model?.screen == .check }
        model.stop()
    }

    func testAnotherWorkspaceGetsItsOwnModel() async {
        let app = AppState.isolated()
        let draft = HeldDraft()
        let (oldDaemon, newDaemon) = (SetupDaemon(), SetupDaemon())
        let (old, next) = (model(oldDaemon, draft: draft), model(newDaemon))
        app.inboxSetup.attach(old)
        await old.load()
        old.words = "less of #release"
        old.setUp()
        await eventually { draft.gate.isHolding }

        app.inboxSetup.attach(next)
        XCTAssertTrue(app.inboxSetup.model === next)
        draft.gate.release()
        await eventually { draft.ended }
        XCTAssertTrue(draft.wasCancelled)
        await next.load()
        await turns()
        XCTAssertEqual(old.rules, [], "the late answer goes nowhere")
        XCTAssertEqual(next.rules, [])
        XCTAssertEqual(next.words, "")
        XCTAssertEqual(next.screen, .words)
        await app.inboxSetup.finishForQuit()
    }

    /// What was typed in the last half second goes to the workspace it was
    /// typed in, and only there.
    func testTheLastWordsStayInTheirWorkspace() async {
        let app = AppState.isolated()
        let (oldDaemon, newDaemon) = (SetupDaemon(), SetupDaemon())
        let (old, next) = (model(oldDaemon), model(newDaemon))
        app.inboxSetup.attach(old)
        await old.load()
        old.words = "less of #release"
        app.inboxSetup.attach(next)
        await next.load()
        await eventually { oldDaemon.keptWords == ["less of #release"] }
        await app.inboxSetup.finishForQuit()
        XCTAssertEqual(newDaemon.keptWords, [])
        XCTAssertEqual(clock.now.offset, .zero, "nothing waited")
    }

    /// The tower of the workspace that was left does not answer: the new one
    /// works at once, and a quit then waits for no more than the old words' 2 s.
    func testAnotherWorkspaceDoesNotWaitForTheOldOne() async {
        let app = AppState.isolated()
        let (oldDaemon, newDaemon) = (SetupDaemon(), SetupDaemon())
        let (old, next) = (model(oldDaemon), model(newDaemon))
        app.inboxSetup.attach(old)
        await old.load()
        old.words = "less of #release"
        oldDaemon.stopsAnsweringWrites()
        app.inboxSetup.attach(next)
        await next.load()
        XCTAssertEqual(next.screen, .words)
        await eventually { oldDaemon.isHoldingAWrite && self.clock.hasSleeper(at: .seconds(2)) }

        var ended = false
        let quit = Task {
            await app.inboxSetup.finishForQuit()
            ended = true
        }
        await turns()
        XCTAssertFalse(ended, "the old words still have their time")
        clock.advance(by: .seconds(2))
        await quit.value
        XCTAssertEqual(newDaemon.keptWords, [])
        endHeldWrites()
    }

    // MARK: - The quit

    func testQuitFinishesTheSetupBeforeTheDaemonStops() async {
        let app = AppState.isolated()
        let daemon = SetupDaemon()
        let model = model(daemon)
        app.inboxSetup.attach(model)
        await model.load()
        model.words = "less of #release"
        var steps: [String] = []
        func step(_ name: String) {
            steps.append("\(name), kept: \(daemon.keptWords.count), no new daemon: \(app.stoppingForGood)")
        }
        app.chatShutdownCLI = { step("chat") }
        daemon.onWrite = { [weak app] in
            steps.append("words, no new daemon: \(app?.stoppingForGood == true)")
        }
        let replied = expectation(description: "replied")
        _ = TrayAppDelegate.terminateDecision(
            managesLifecycle: true, hasBlockingWork: false, confirmQuit: { .cancel },
            shutdownChat: { await app.endChatsForQuit() }, stopDaemon: { step("daemon") }, reply: { _ in replied.fulfill() })
        await fulfillment(of: [replied], timeout: 10)
        XCTAssertEqual(steps, [
            "words, no new daemon: true",
            "chat, kept: 1, no new daemon: true",
            "daemon, kept: 1, no new daemon: true"
        ])
        XCTAssertEqual(daemon.keptWords, ["less of #release"])
    }

    func testQuitKeepsAWordStillBeingComposed() async throws {
        let app = AppState.isolated()
        app.chatShutdownCLI = {}
        let daemon = SetupDaemon()
        let model = model(daemon)
        app.inboxSetup.attach(model)
        await model.load()
        model.words = "less of "
        let host = NSHostingView(rootView: CommentTextEditor(text: Binding(get: { model.words }, set: { model.words = $0 })))
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 520, height: 400), styleMask: [.titled], backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        host.layoutSubtreeIfNeeded()
        func find(_ view: NSView) -> NSTextView? {
            view as? NSTextView ?? view.subviews.lazy.compactMap(find).first
        }
        let field = try XCTUnwrap(find(host))
        XCTAssertTrue(window.makeFirstResponder(field))
        let end = field.string.utf16.count
        field.setSelectedRange(NSRange(location: end, length: 0))
        field.setMarkedText("#release", selectedRange: NSRange(location: 8, length: 0),
                            replacementRange: NSRange(location: NSNotFound, length: 0))
        XCTAssertTrue(field.hasMarkedText())
        XCTAssertEqual(model.words, "less of ", "the model does not have the phrase yet")

        await app.endChatsForQuit()
        XCTAssertEqual(daemon.keptWords, ["less of #release"])
    }

    func testQuitIsNotHeldByADeadTower() async {
        let app = AppState.isolated()
        let daemon = SetupDaemon()
        let model = model(daemon)
        app.inboxSetup.attach(model)
        await model.load()
        model.words = "less of #release"
        daemon.stopsAnsweringWrites()
        var ended = false
        let quit = Task {
            await app.finishInboxSetupForQuit()
            ended = true
        }
        await eventually { daemon.isHoldingAWrite && self.clock.hasSleeper(at: .seconds(2)) }
        clock.advance(by: .milliseconds(1_999))
        await turns()
        XCTAssertFalse(ended)
        clock.advance(by: .milliseconds(1))
        await quit.value
        XCTAssertEqual(daemon.keptWords, [])
        endHeldWrites()
    }

    // MARK: - Words from a chat

    func testReceiveOpensTheRightPlace() async {
        let first = AppState.isolated()
        let new = model(SetupDaemon())
        first.inboxSetup.attach(new)
        await new.load()
        XCTAssertNil(first.receiveInboxSetup(words: "less of #release"))
        XCTAssertEqual(new.words, "less of #release")
        XCTAssertTrue(first.inboxSetup.showsSetup(Self.feed("new")))
        XCTAssertEqual(first.inboxSetup.tuneRequests, 0)

        let later = AppState.isolated()
        let set = model(SetupDaemon(state: "rules"))
        later.inboxSetup.attach(set)
        await set.load()
        XCTAssertNil(later.receiveInboxSetup(words: "less of #release"))
        XCTAssertEqual(later.selectedDestination, .inbox)
        XCTAssertFalse(later.inboxSetup.openedByItself)
        XCTAssertEqual(later.inboxSetup.tuneRequests, 1)
    }

    /// The Inbox was not opened in this run, so nothing has told the state.
    func testReceiveBeforeAnyReadStillFindsThePlace() async {
        let app = AppState.isolated()
        let set = model(SetupDaemon(state: "rules"))
        app.inboxSetup.attach(set)
        await app.receiveInboxSetup(words: "less of #release")?.value
        XCTAssertEqual(set.words, "less of #release")
        XCTAssertEqual(app.selectedDestination, .inbox)
        XCTAssertEqual(app.inboxSetup.tuneRequests, 1)

        let left = AppState.isolated()
        left.inboxSetup.attach(model(SetupDaemon(state: "rules")))
        let reading = left.receiveInboxSetup(words: "less of #release")
        left.pickedDestination = .targets
        await reading?.value
        XCTAssertEqual(left.selectedDestination, .targets, "the owner has gone elsewhere")
        XCTAssertEqual(left.inboxSetup.tuneRequests, 0)
    }

    /// The feed tells the state before the setup was ever read. Until a read
    /// the model keeps nothing, so a quit would lose the words.
    func testReceiveReadsASetupOnlyTheFeedKnows() async throws {
        for state in ["new", "rules"] {
            let app = AppState.isolated()
            let daemon = SetupDaemon(state: state)
            let model = model(daemon)
            try await open(app, feedState: state, model)
            XCTAssertEqual(model.state, "")

            await app.receiveInboxSetup(words: "less of #release")?.value
            XCTAssertEqual(model.state, state, "it was read")
            XCTAssertEqual(app.selectedDestination, .inbox, state)
            XCTAssertEqual(app.inboxSetup.openedByItself, state == "new", state)
            XCTAssertEqual(app.inboxSetup.tuneRequests, state == "new" ? 0 : 1, state)
            await app.inboxSetup.finishForQuit()
            XCTAssertEqual(daemon.keptWords, ["less of #release"], state)
        }
    }

    /// Right after Looks Right the feed still says "new".
    func testReceiveBelievesTheModelOverAnOlderFeed() async throws {
        let app = AppState.isolated()
        let model = model(SetupDaemon(state: "rules"))
        try await open(app, feedState: "new", model)
        await model.load()

        XCTAssertNil(app.receiveInboxSetup(words: "less of #release"))
        XCTAssertFalse(app.inboxSetup.openedByItself)
        XCTAssertEqual(app.inboxSetup.tuneRequests, 1)
        app.openInboxByItself()
        XCTAssertFalse(app.inboxSetup.showsSetup(Self.feed("new")), "the setup is done")
    }

    /// The other way round: the setup was finished elsewhere since the read.
    func testReceiveBelievesTheFeedThatTheSetupIsDone() async throws {
        let app = AppState.isolated()
        let model = model(SetupDaemon(state: "new"))
        try await open(app, feedState: "skipped", model)
        await model.load()

        XCTAssertNil(app.receiveInboxSetup(words: "less of #release"))
        XCTAssertFalse(app.inboxSetup.openedByItself)
        XCTAssertEqual(app.inboxSetup.tuneRequests, 1)
    }

    /// The feed is behind and the model has read nothing: the read decides.
    func testReceiveGoesOnToTuneWhenTheReadSaysSo() async throws {
        let app = AppState.isolated()
        try await open(app, feedState: "new", model(SetupDaemon(state: "rules")))
        await app.receiveInboxSetup(words: "less of #release")?.value
        XCTAssertFalse(app.inboxSetup.openedByItself)
        XCTAssertEqual(app.inboxSetup.tuneRequests, 1)
    }

    // MARK: - A chat's Set Up Inbox button

    private static let link = "watchtower-nav://inbox-setup?words=less%20of%20%23release"

    private func opened(_ daemon: SetupDaemon, draft: HeldDraft = HeldDraft()) async -> (AppState, InboxSetupViewModel) {
        let app = AppState.isolated()
        let model = model(daemon, draft: draft)
        app.inboxSetup.attach(model)
        await model.load()
        app.selectedDestination = .targets
        app.isHelpChatShown = true
        return (app, model)
    }

    /// The words join the owner's own and the setup opens. No save, no AI.
    func testOpeningTheLinkSavesNothing() async throws {
        let (daemon, draft) = (SetupDaemon(), HeldDraft())
        let (app, model) = await opened(daemon, draft: draft)
        model.words = "Mail from finance"
        app.openNavLink(try XCTUnwrap(URL(string: Self.link)))
        XCTAssertEqual(model.words, "Mail from finance\nless of #release")
        XCTAssertTrue(app.inboxSetup.showsSetup(Self.feed("new")))
        XCTAssertFalse(app.isHelpChatShown)
        await turns() // what the press started runs before the quit stops it
        await app.inboxSetup.finishForQuit()
        XCTAssertFalse(daemon.commands.isEmpty)
        XCTAssertFalse(daemon.commands.contains(TowerCommand.inboxSetupSave.rawValue))
        XCTAssertEqual(draft.calls, 0)
    }

    func testWhenSetUpItOpensTune() async throws {
        for (link, words) in [(Self.link, "less of #release"), ("watchtower-nav://inbox-setup", "")] {
            let daemon = SetupDaemon(state: "rules")
            let (app, model) = await opened(daemon)
            app.openNavLink(try XCTUnwrap(URL(string: link)))
            XCTAssertEqual(app.selectedDestination, .inbox, link)
            XCTAssertFalse(app.inboxSetup.openedByItself, link)
            XCTAssertEqual(app.inboxSetup.tuneRequests, 1, link)
            XCTAssertEqual(model.words, words)
            await turns() // what the press started runs before the quit stops it
            await app.inboxSetup.finishForQuit()
            XCTAssertFalse(daemon.commands.contains(TowerCommand.inboxSetupSave.rawValue), link)
        }
    }

    func testALinkWithoutWordsKeepsTheField() async {
        let daemon = SetupDaemon()
        let (app, model) = await opened(daemon)
        model.words = "Mail from finance"
        app.openNavLink(NavLink.url("inbox-setup"))
        XCTAssertEqual(model.words, "Mail from finance")
        XCTAssertTrue(app.inboxSetup.showsSetup(Self.feed("new")))
        await turns() // what the press started runs before the quit stops it
        await app.inboxSetup.finishForQuit()
        XCTAssertFalse(daemon.commands.contains(TowerCommand.inboxSetupSave.rawValue))
    }

    /// As every screen link: no words land in the field behind the tour.
    func testTheLinkWaitsWhileTheTourIsShown() async throws {
        let (app, model) = await opened(SetupDaemon())
        app.openWelcomeTour()
        app.openNavLink(try XCTUnwrap(URL(string: Self.link)))
        XCTAssertEqual(app.selectedDestination, .targets)
        XCTAssertTrue(model.words.isEmpty)
    }

    func testALinkThatCannotBeReadDoesNothing() async throws {
        let (app, model) = await opened(SetupDaemon())
        app.openNavLink(try XCTUnwrap(URL(string: Self.link + "&save=1")))
        XCTAssertEqual(app.selectedDestination, .targets)
        XCTAssertTrue(app.isHelpChatShown)
        XCTAssertTrue(model.words.isEmpty)
    }

    // MARK: - Helpers

    private static func feed(_ state: String?) -> Feed {
        Feed(v: 1, builtAt: "", folders: [], cards: [], setup: state.map {
            FeedSetup(state: $0, freshStart: "done", freshStartAt: 0, freshStartError: "", waiting: 0)
        })
    }

    /// The app's Inbox over a tower whose feed says the setup is in `feedState`,
    /// and `model` as its setup.
    private func open(_ app: AppState, feedState: String, _ model: InboxSetupViewModel) async throws {
        let suite = "InboxSetupRoutingTests"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        app.initActionStrip(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: defaults)
        app.inboxSetup.attach(model)
        let strip = try XCTUnwrap(app.actionStripViewModel)
        await strip.follow(FeedCaseTransport(serving: Self.feed(feedState), pool: pool))
        XCTAssertEqual(strip.towerFeed?.setup?.state, feedState)
    }

    /// The live model over `daemon`, as the app builds it, on the test's clock.
    private func model(_ daemon: SetupDaemon, draft: any InboxSetupDrafting = HeldDraft()) -> InboxSetupViewModel {
        .over(daemon, reader: pool, draft: draft, clock: clock)
    }

    private func eventually(line: UInt = #line, _ condition: () -> Bool) async {
        let held = await settles(condition)
        XCTAssertTrue(held, "it never happened", line: line)
    }

    /// Lets everything already started run, before checking that nothing came.
    private func turns() async {
        for _ in 0..<500 { await Task.yield() }
    }

    /// Past the client's own limit, so a held write's task ends with the test.
    private func endHeldWrites() {
        clock.advance(by: TowerTiming.writeAnswerLimit)
    }
}

/// One workspace's daemon: it answers the setup's reads and records the words
/// it is asked to keep.
private final class SetupDaemon: TowerTransport, @unchecked Sendable {
    private struct State {
        var commands: [String] = []
        var kept: [String] = []
        var isSilent = false
        var isHolding = false
        var onWrite: (@MainActor @Sendable () -> Void)?
    }

    private let state = OSAllocatedUnfairLock(initialState: State())
    private let setup: String

    init(state: String = "new") {
        setup = state
    }

    /// Every command it was sent, answered or not.
    var commands: [String] { state.withLock { $0.commands } }
    var keptWords: [String] { state.withLock { $0.kept } }
    var isHoldingAWrite: Bool { state.withLock { $0.isHolding } }
    var onWrite: (@MainActor @Sendable () -> Void)? {
        get { state.withLock { $0.onWrite } }
        set { state.withLock { $0.onWrite = newValue } }
    }

    func stopsAnsweringWrites() {
        state.withLock { $0.isSilent = true }
    }

    func call(_ request: Request) async throws -> Response {
        state.withLock { $0.commands.append(request.command) }
        switch TowerCommand(rawValue: request.command) {
        case .towerHello:
            return try ok(request, HelloResponse(
                interfaceVersion: InterfaceVersion.current, build: "test", syncPaused: false, noSync: false))
        case .inboxSetupGet:
            return try ok(request, InboxSetupGetResponse(
                state: setup, words: "", revision: 1, freshStart: "done", freshStartAt: 0, waiting: 0, hasData: false,
                rules: [], guesses: []))
        case .chatDraftSave:
            if state.withLock({ $0.isSilent }) {
                state.withLock { $0.isHolding = true }
                try await Task.sleep(for: .seconds(3_600)) // until the client gives up on it
            }
            let save = try JSONDecoder().decode(ChatDraftSaveRequest.self, from: request.params?.data ?? Data())
            let kept = try JSONDecoder().decode(InboxSetupKept.self, from: Data(save.text.utf8))
            await onWrite?()
            state.withLock { $0.kept.append(kept.words) }
            return try ok(request, ChatDone())
        default:
            return Response(id: request.id, status: .refused)
        }
    }

    func watch(_ request: Request) -> AsyncThrowingStream<ChangedEvent, Error> {
        AsyncThrowingStream { $0.finish(throwing: TowerTransportError.down) }
    }

    private func ok(_ request: Request, _ value: some Encodable) throws -> Response {
        Response(id: request.id, status: .ok, result: try RawJSON(data: JSONEncoder().encode(value)))
    }
}

/// An AI call that answers one rule once released, also after its cancel.
@MainActor
private final class HeldDraft: InboxSetupDrafting {
    let gate = HeldGate()
    private(set) var calls = 0
    private(set) var ended = false
    private(set) var wasCancelled = false

    nonisolated init() {}

    func draft(words: String, important: [InboxSetupMark]) async throws -> InboxSetupDraft {
        calls += 1
        await gate.pass()
        ended = true
        wasCancelled = Task.isCancelled
        return InboxSetupDraft(rules: [InboxRule(
            key: "", action: "fold", label: "Fold #release", origin: "words", senders: [], channels: ["1:C1"],
            projects: [], kinds: [], unreadable: false)], wishes: [])
    }
}
