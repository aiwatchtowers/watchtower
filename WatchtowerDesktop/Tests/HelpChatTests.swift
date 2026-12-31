import ChatUI
import ChatWire
import GRDB
import SwiftUI
import ViewInspector
import WatchtowerChatText
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// The help chat beside the work chat (quiet start spec §4.1): where a question goes, what stays untouched, and what the
/// help panel does.
@MainActor
final class HelpChatTests: XCTestCase {
    private static let question = "What is a target for?"
    private static let section = GuideSection(path: "features/targets.md", anchor: "why-use-it")

    private var manager: DatabaseManager!
    private var path: String!
    private var suite = ""
    private var defaults: UserDefaults!
    private var engine: HelpChatEngine!
    private var app: AppState!
    private var apps: [AppState] = []

    override func setUp() async throws {
        _ = NSApplication.shared // ⌘/ asks it for the key window
        (manager, path) = try TestDatabase.createDatabaseManager()
        suite = "HelpChatTests.\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        engine = HelpChatEngine()
        app = try await launch()
    }

    override func tearDown() async throws {
        for app in apps { stop(app) }
        apps = []
        app = nil
        UserDefaults.standard.removePersistentDomain(forName: suite)
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Helpers

    /// The app on this database: again, it is the next launch.
    private func launch() async throws -> AppState {
        let app = AppState.isolated()
        app.databaseManager = manager
        let engine = try XCTUnwrap(engine)
        engine.pool = manager.dbPool
        app.chatEnvironment = ChatEnvironment(client: engine, clock: NoSleep(), defaults: defaults) { engine.now }
        app.selectedDestination = .targets
        apps.append(app)
        app.ensureChatViewModels()
        let help = try XCTUnwrap(app.helpViewModel)
        if engine.state == .connected { await until("the list is read") { help.list.store.list != nil } }
        return app
    }

    /// Quits and starts again, the last help chat's note written.
    private func relaunch() async throws {
        await quit()
        app = try await launch()
    }

    private func quit() async {
        await until("the help chat is noted") { self.defaults.object(forKey: AppState.lastHelpChatKey(self.manager)) != nil }
        stop(app)
    }

    /// The app's own note of the last help chat, as an earlier launch left it.
    private func note(_ id: Int64) async throws {
        let createdAt = try await manager.dbPool.read {
            try Double.fetchOne($0, sql: "SELECT created_at FROM chat_conversations WHERE id = ?", arguments: [id])
        }
        defaults.set(["id": Int(id), "createdAt": try XCTUnwrap(createdAt)] as [String: Any], forKey: AppState.lastHelpChatKey(manager))
    }

    private func stop(_ app: AppState) {
        for chat in [app.chatViewModel, app.helpViewModel].compactMap({ $0 }) {
            chat.conversation.stop()
            chat.list.stop()
        }
    }

    private var work: ChatViewModel { app.chatViewModel! } // swiftlint:disable:this force_unwrapping
    private var help: ChatViewModel { app.helpViewModel! } // swiftlint:disable:this force_unwrapping

    private func until(_ what: String, line: UInt = #line, _ condition: () -> Bool) async {
        let holds = await settles(condition)
        XCTAssertTrue(holds, what, line: line)
    }

    /// Gives what should not happen the turns to happen.
    private func rest() async { _ = await settles(turns: 300) { false } }

    private func ask(_ text: String = question, guide: GuideSection? = section) async { await app.askHelp(text, guide: guide) }

    /// Asks and ends the answer; the help chat it went to.
    @discardableResult
    private func askAndFinish(_ text: String = question) async throws -> Int64 {
        let sent = engine.turns.count
        await ask(text)
        // After a relaunch it waits for the chat's feed first.
        await until("it is sent") { self.engine.turns.count > sent }
        let chat = try XCTUnwrap(engine.turns.last?.conversationID)
        await until("the engine answers") { self.engine.isAnswering(chat) }
        engine.finish(chat)
        await until("the answer is read") { self.help.activity(in: chat)?.isAnswering != true }
        // A chat the list still calls answering is kept whatever its age.
        await until("the lists have the end") {
            self.engine.holdsList || [self.help, self.work].allSatisfy { model in
                model.list.conversations.first { $0.id == chat }?.state != .answering
            }
        }
        return chat
    }

    /// The work chat on screen in Chats' model, with `queued` waiting behind its running answer and `draft` in the box.
    private func workChat(queued: [String] = [], draft: String = "") async -> Int64 {
        let chat = engine.addChat("Quarter plan")
        work.select(conversationID: chat)
        if !queued.isEmpty {
            engine.startTurn(in: chat)
            await until("the work chat answers") { self.work.conversation.isTurnRunning }
            for text in queued {
                work.composer.draft = text
                await work.sendDraft()
            }
            XCTAssertEqual(work.composer.queued.map(\.preview), queued)
        }
        work.composer.draft = draft
        return chat
    }

    private func panel() throws -> some View {
        let kind = try XCTUnwrap(app.chatPanel)
        return HelpChatPanel(chatVM: kind == .help ? help : work, kind: kind).environment(app)
    }

    private func press(_ button: String) throws { try panel().inspect().find(button: button).tap() }

    private func isDisabled(_ button: String) throws -> Bool { try panel().inspect().find(button: button).isDisabled() }

    // MARK: - Which chat

    func testAQuestionGoesToAFreshHelpChatElseToANewOne() async throws {
        let first = try await askAndFinish("One")
        XCTAssertEqual(app.chatPanel, .help)
        XCTAssertEqual(engine.turns.last?.screenContext, app.currentScreenContext().block)

        engine.now += ChatLandingPolicy.resumeWindow - 1
        let second = try await askAndFinish("Two")
        XCTAssertEqual(second, first, "just under 2 hours")

        engine.now += ChatLandingPolicy.resumeWindow
        let third = try await askAndFinish("Three")
        XCTAssertNotEqual(third, first, "exactly 2 hours")

        _ = engine.remove(third)
        await until("the list says so") { !self.help.list.conversations.contains { $0.id == third } }
        await ask("Four")
        let fourth = try XCTUnwrap(engine.turns.last?.conversationID)
        XCTAssertNotEqual(fourth, third, "deleted or archived")

        engine.now += 3 * ChatLandingPolicy.resumeWindow
        await until("the answer runs") { self.help.conversation.isTurnRunning }
        await ask("Five")
        XCTAssertEqual(help.conversationID, fourth, "still answering")
        XCTAssertEqual(help.composer.queued.map(\.preview), ["Five"])
        for case let .new(projectID, _) in engine.ops { XCTAssertNil(projectID, "outside any project") }
    }

    func testTheHelpChatIsRememberedForItsDatabase() async throws {
        let first = try await askAndFinish()
        try await relaunch()
        XCTAssertNil(help.conversationID)
        let again = try await askAndFinish()
        XCTAssertEqual(again, first)

        stop(app)
        let (other, otherPath) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: otherPath) }
        let mine = manager
        manager = other
        app = try await launch()
        manager = mine
        let elsewhere = try await askAndFinish()
        XCTAssertNotEqual(elsewhere, first)
    }

    /// Start fresh puts a new database at the same path, and its chats have the old ids again: the note names a help chat
    /// only while it is the same chat.
    func testAHelpChatOfAnEarlierDatabaseIsNeverUsed() async throws {
        let id = try await askAndFinish("One")
        await quit()
        _ = engine.remove(id)
        engine.now += 60
        engine.addChat("Quarter plan", id: id)
        app = try await launch()
        let next = try await askAndFinish("Two")
        XCTAssertNotEqual(next, id)
        XCTAssertEqual(engine.asked(in: id), ["Quarter plan"], "a work chat")
        try await relaunch()
        let last = try await askAndFinish("Three")
        XCTAssertEqual(last, next, "the new one is remembered")
    }

    /// The same for help's unsent new chat: a new database's empty chat under its id is not discarded.
    func testAnUnsentHelpChatOfAnEarlierDatabaseDiscardsNothing() async throws {
        help.composer.draft = "How"
        await help.draftStarted()
        let id = try XCTUnwrap(help.landingDraftID)
        await help.engineCallsSettled()
        stop(app)
        _ = engine.remove(id)
        engine.now = Date().addingTimeInterval(60)
        engine.addDraft(id: id)
        app = try await launch()
        await help.flushDiscards()
        await help.engineCallsSettled()
        XCTAssertFalse(engine.discarded.contains(id))
        XCTAssertTrue(engine.chatIDs.contains(id))
        app = try await launch()
        await help.flushDiscards()
        XCTAssertFalse(engine.discarded.contains(id), "nor at a later start")
    }

    /// The list is not read yet (the app has just started): the database tells the same.
    func testTheDatabaseTellsBeforeTheList() async throws {
        let now = engine.now.timeIntervalSince1970
        let ids = try await manager.dbPool.write { db in
            try [now - 60, now - 3 * 3600].map { try TestDatabase.insertChatConversation(db, title: "Help", updatedAt: $0) }
        }
        engine.report(.unavailable)
        for (id, isFresh) in zip(ids, [true, false]) {
            try await note(id)
            app = try await launch()
            await until("out of reach") { self.help.conversation.reachability == .unavailable }
            await ask()
            XCTAssertEqual(help.conversationID, isFresh ? id : nil)
        }
        try await manager.dbPool.write { try $0.execute(sql: "UPDATE chat_conversations SET archived_at = 1") }
        try await note(ids[0])
        app = try await launch()
        await ask()
        XCTAssertNil(help.conversationID, "archived")
    }

    func testChoice() {
        let now = Date(timeIntervalSince1970: 1_000_000)
        func last(_ age: TimeInterval, archived: Bool = false, answering: Bool = false) -> ChatLandingPolicy.LastConversation {
            .init(id: 7, updatedAt: now - age, isArchived: archived, hasMessages: true, isStreaming: answering)
        }
        XCTAssertEqual(HelpChatChoice.decide(last: nil, now: now), .landing)
        XCTAssertEqual(HelpChatChoice.decide(last: last(7199), now: now), .resume(7))
        XCTAssertEqual(HelpChatChoice.decide(last: last(7200), now: now), .landing)
        XCTAssertEqual(HelpChatChoice.decide(last: last(0, archived: true), now: now), .landing)
        XCTAssertEqual(HelpChatChoice.decide(last: last(9000, answering: true), now: now), .resume(7))
    }

    func testABlankQuestionAndOneUnderTheTourDoNothing() async throws {
        await ask("  \n")
        XCTAssertNil(app.chatPanel)
        app.openWelcomeTour()
        try XCTSkipUnless(app.isWelcomeTourShown)
        await ask()
        XCTAssertNil(app.chatPanel)
        XCTAssertTrue(engine.turns.isEmpty)
    }

    // MARK: - The work chat is not touched

    func testTheWorkChatItsReplyQueueAndDraftAreUntouched() async throws {
        let chat = await workChat(queued: ["Then this", "And that"], draft: "Half a thought")
        work.composer.addQuote("Q3 is late")
        await ask()
        XCTAssertEqual(work.conversationID, chat)
        XCTAssertTrue(work.conversation.isTurnRunning)
        XCTAssertEqual(work.composer.queued.map(\.preview), ["Then this", "And that"])
        XCTAssertEqual(work.composer.draft, "Half a thought")
        XCTAssertEqual(work.composer.quotes.map(\.quote), ["Q3 is late"])

        engine.finish(chat)
        await until("the first queued message goes") { self.engine.turns(in: chat) == ["Then this"] && self.engine.isAnswering(chat) }
        engine.finish(chat)
        await until("the second goes") { self.engine.turns(in: chat) == ["Then this", "And that"] }
        XCTAssertEqual(work.composer.draft, "Half a thought")
        XCTAssertNotEqual(help.conversationID, chat)

        // The new-chat screen.
        work.showLanding()
        work.composer.draft = "A new plan"
        await ask("Another?")
        XCTAssertTrue(work.isOnLanding)
        XCTAssertNil(work.conversationID)
        XCTAssertEqual(work.composer.draft, "A new plan")
    }

    func testStartingHelpNeverDiscardsTheWorkChatsNewChat() async throws {
        work.composer.draft = "A new plan"
        await work.draftStarted()
        let mine = try XCTUnwrap(work.landingDraftID)
        help.composer.draft = "How"
        await help.draftStarted()
        let helps = try XCTUnwrap(help.landingDraftID)
        XCTAssertNotEqual(mine, helps)
        // Both drafts are saved, with when they were created.
        await work.engineCallsSettled()
        await help.engineCallsSettled()

        for (role, stale) in [(ChatViewModel.Role.help, helps), (.work, mine)] {
            let before = engine.discarded
            let next = ChatViewModel(client: engine, dbPool: manager.dbPool, provider: .claude, defaults: defaults, role: role)
            next.start()
            await next.flushDiscards()
            await next.engineCallsSettled()
            XCTAssertEqual(Array(engine.discarded.dropFirst(before.count).uniqued()), [stale], "\(role): only its own")
            next.conversation.stop()
            next.list.stop()
        }
    }

    /// First use in a launch: the work chat's new chat, warm and unsent, is still there.
    func testTheFirstQuestionOfALaunchLeavesTheUnsentNewChat() async throws {
        work.composer.draft = "A new plan"
        await work.draftStarted()
        let mine = try XCTUnwrap(work.landingDraftID)
        await ask()
        await help.engineCallsSettled()
        await work.engineCallsSettled()
        XCTAssertEqual(work.landingDraftID, mine)
        XCTAssertFalse(engine.discarded.contains(mine))
        XCTAssertTrue(engine.chatIDs.contains(mine))
    }

    func testChatsAndCommandSlashStillOpenTheWorkChat() async throws {
        let chat = await workChat()
        try await askAndFinish()
        app.toggleHelpChat()
        XCTAssertEqual(app.chatPanel, .ask)
        XCTAssertEqual(work.conversationID, chat)

        app.selectedDestination = .chat
        app.chatPanelFollowsTab()
        XCTAssertNil(app.chatPanel, "⌘/'s panel closes as today")
        work.enterTab(rememberedConversationID: chat, lastViewedAt: engine.now, now: engine.now)
        XCTAssertTrue(work.isShowing(conversationID: chat))
    }

    // MARK: - Sending

    func testAQuestionWaitsBehindARunningHelpReply() async throws {
        await ask("One")
        let chat = try XCTUnwrap(help.conversationID)
        await until("the answer runs") { self.help.conversation.isTurnRunning }
        help.composer.draft = "typed"
        await ask("Two")
        XCTAssertEqual(engine.turns(in: chat), ["One"])
        XCTAssertEqual(help.composer.queued.map(\.preview), ["Two"])
        engine.finish(chat)
        await until("it goes") { self.engine.turns(in: chat) == ["One", "Two"] }
        XCTAssertEqual(help.composer.draft, "typed")
    }

    /// Two presses in a row: the second waits for the first one's answer, in its chat, however late the engine tells of
    /// the turn it started.
    func testTwoQuestionsInARowGoToOneChat() async throws {
        let engine = try XCTUnwrap(engine)
        engine.beforeTurn = { (engine.holdsFeeds, engine.holdsList) = (true, true) }
        // As two buttons press: in this order on the main actor.
        let presses = ["One", "Two"].map { text in Task { await self.ask(text) } }
        for press in presses { await press.value }
        await ask("Three")
        XCTAssertEqual(engine.chatIDs.count, 1)
        let chat = try XCTUnwrap(help.conversationID)
        XCTAssertEqual(engine.asked(in: chat), ["One"])
        XCTAssertEqual(help.composer.queued.map(\.preview), ["Two", "Three"])
        XCTAssertEqual(help.composer.draft, "")

        engine.beforeTurn = {}
        engine.catchUp()
        await until("the answer runs") { self.help.conversation.isTurnRunning }
        for sent in [["One", "Two"], ["One", "Two", "Three"]] {
            engine.finish(chat)
            await until("the next goes") { engine.asked(in: chat) == sent }
        }
        XCTAssertEqual(engine.turns.count, 3, "none is refused")
        XCTAssertEqual(help.composer.draft, "")
    }

    /// The first question failed at once: the list still has its chat as an empty one.
    func testAQuestionAfterAQuickEndGoesToTheSameChat() async throws {
        let engine = try XCTUnwrap(engine)
        engine.beforeTurn = { engine.holdsList = true }
        await ask("One")
        let chat = try XCTUnwrap(help.conversationID)
        engine.finish(chat, code: "auth")
        await until("the error is read") { self.help.messages.last?.errorCode == "auth" }
        XCTAssertEqual(help.list.conversations.first { $0.id == chat }?.title, "")
        await ask("Two")
        XCTAssertEqual(help.conversationID, chat)
        XCTAssertEqual(engine.asked(in: chat), ["One", "Two"])
    }

    /// Typed text has just made the new chat and its feed is not read: the question that waited for it makes this the help
    /// chat, as a Send does.
    func testAQuestionQueuedOnTheNewChatsDraftMakesItTheHelpChat() async throws {
        engine.holdsSnapshots = true
        help.composer.draft = "typed"
        await help.draftStarted()
        let chat = try XCTUnwrap(help.landingDraftID)
        await ask("One")
        XCTAssertEqual(help.composer.queued.map(\.preview), ["One"])
        XCTAssertTrue(try isDisabled("Open in Chats"))
        engine.catchUp()
        await until("it goes") { self.engine.asked(in: chat) == ["One"] }
        // The feed may tell of the turn before its echo is here.
        await until("it is the chat on screen") { self.help.isShowing(conversationID: chat) }
        XCTAssertNil(help.landingDraftID)
        XCTAssertFalse(try isDisabled("Open in Chats"))
        XCTAssertEqual(help.composer.draft, "typed")
        engine.finish(chat)
        try await relaunch()
        try await askAndFinish("Two")
        XCTAssertEqual(engine.asked(in: chat), ["One", "Two"], "remembered")
    }

    /// While a Send is on its way the question is in the panel already, and goes after its answer.
    func testAQuestionBehindASendShowsInThePanelAtOnce() async throws {
        let chat = try await askAndFinish("One")
        app.chatPanel = nil
        let gate = HeldGate()
        engine.beforeTurn = { await gate.pass() }
        help.composer.draft = "typed"
        let send = Task { await self.help.sendDraft() }
        await until("it is on its way") { gate.isHolding }
        let press = Task { await self.ask("Two") }
        await until("the panel has it") { self.help.composer.visibleQueued.map(\.preview) == ["Two"] }
        XCTAssertEqual(app.chatPanel, .help)
        gate.release()
        await send.value
        await press.value
        await until("the answer runs") { self.help.conversation.isTurnRunning }
        XCTAssertEqual(engine.asked(in: chat), ["One", "typed"])
        engine.finish(chat)
        await until("it goes") { self.engine.asked(in: chat) == ["One", "typed", "Two"] }
    }

    /// After a relaunch the list says the help chat is answering before its feed is read.
    func testAQuestionToAnAnsweringChatWaitsForItsFeed() async throws {
        await ask("One")
        let chat = try XCTUnwrap(help.conversationID)
        await quit()
        engine.holdsSnapshots = true
        app = try await launch()
        await ask("Two")
        XCTAssertEqual(help.conversationID, chat)
        XCTAssertEqual(engine.turns.map(\.text), ["One"], "not sent into the running answer")
        XCTAssertEqual(help.composer.queued.map(\.preview), ["Two"])
        XCTAssertEqual(help.composer.draft, "")
        engine.catchUp()
        await until("the answer runs") { self.help.conversation.isTurnRunning }
        engine.finish(chat)
        await until("it goes") { self.engine.asked(in: chat) == ["One", "Two"] }
    }

    func testUnreachableChatKeepsTheQuestionInTheHelpBox() async throws {
        enum Last: CaseIterable { case fresh, none, old }
        for last in Last.allCases {
            engine = HelpChatEngine()
            defaults.removeObject(forKey: AppState.lastHelpChatKey(manager))
            app = try await launch()
            var chat: Int64?
            if last != .none { chat = try await askAndFinish("Earlier") }
            if last == .old { engine.now += ChatLandingPolicy.resumeWindow }
            work.composer.draft = "Half a thought"
            help.composer.draft = "typed"
            let sent = engine.turns.count

            engine.report(.unavailable)
            await until("out of reach") { self.help.conversation.reachability == .unavailable }
            await ask()
            XCTAssertEqual(app.chatPanel, .help)
            XCTAssertEqual(help.composer.draft, "typed\n\n\(Self.question)", "\(last)")
            XCTAssertNotNil(help.composer.stateLine, "\(last): the chat's own line")
            XCTAssertEqual(help.conversationID, last == .fresh ? chat : nil, "\(last)")
            XCTAssertEqual(work.composer.draft, "Half a thought")
            XCTAssertNil(work.conversationID)

            app.chatPanel = nil
            engine.report(.connected)
            await until("back") { self.help.conversation.reachability == .connected }
            await rest()
            XCTAssertEqual(engine.turns.count, sent, "\(last): never sent by itself")
            XCTAssertEqual(help.composer.draft, "typed\n\n\(Self.question)", "closing keeps the box")
            if last == .none { stop(app) } else { await quit() }
        }
    }

    /// Refused by the engine: it stays too, and the empty chat made for it is a draft, which goes when it is left.
    func testARefusedFirstQuestionStaysInTheBox() async throws {
        engine.refusesTurns = true
        await ask()
        XCTAssertEqual(help.composer.draft, Self.question)
        XCTAssertTrue(help.isOnLanding)
        XCTAssertEqual(help.landingDraftID, engine.chatIDs.first)

        engine.refusesTurns = false
        await help.sendDraft()
        XCTAssertEqual(engine.chatIDs.count, 1, "sent by hand, it goes to that chat")
        XCTAssertNil(help.landingDraftID)
        XCTAssertEqual(help.composer.draft, "")
    }

    /// Quitting before that draft is left: the next launch discards it, as any new chat's draft.
    func testARefusedFirstQuestionsChatGoesAtTheNextLaunch() async throws {
        engine.refusesTurns = true
        await ask()
        let id = try XCTUnwrap(help.landingDraftID)
        await help.engineCallsSettled()
        stop(app)
        app = try await launch()
        await help.flushDiscards()
        XCTAssertTrue(engine.discarded.contains(id))
    }

    // MARK: - The panel

    /// ⌘/ after a relaunch goes on with the last chat, and not with another one a database at the same path has under its id.
    func testThePopupResumesOnlyTheVeryChatLastSeen() async throws {
        let id = engine.addChat("Quarter plan")
        let created = engine.now.timeIntervalSince1970
        let last = LastChatNote(defaults: defaults, workspace: manager.dbPool.path)
        for (noted, resumed) in [(created, id), (created - 60, nil)] {
            last.seen(SavedChat(id: id, createdAt: noted), now: engine.now)
            stop(app)
            app = try await launch()
            app.toggleHelpChat()
            XCTAssertEqual(work.conversationID, resumed)
        }
    }

    /// The work chat's panel shows one project's chats; a new database at the same path starts at All chats.
    func testThePanelsProjectIsNotTakenForAnotherDatabases() async throws {
        let dbPath = try XCTUnwrap(path)
        // The app gives the panel its standard defaults.
        defer {
            for key in UserDefaults.standard.dictionaryRepresentation().keys where key.contains(dbPath) {
                UserDefaults.standard.removeObject(forKey: key)
            }
        }
        try XCTUnwrap(app.chatPanelModel).selectLevel(.project(1))
        stop(app)
        app = try await launch()
        XCTAssertEqual(app.chatPanelModel?.level, .project(1), "the same database")

        stop(app)
        manager = DatabaseManager(pool: try TestDatabase.startFresh(at: dbPath))
        app = try await launch()
        XCTAssertEqual(app.chatPanelModel?.level, .all)
    }

    func testOnePanelAtATime() async throws {
        await ask()
        XCTAssertNoThrow(try panel().inspect().find(text: "Help"))
        XCTAssertThrowsError(try panel().inspect().find(text: "Ask Watchtower"))

        app.toggleHelpChat()
        XCTAssertEqual(app.chatPanel, .ask)
        XCTAssertTrue(app.isHelpChatShown)
        XCTAssertNoThrow(try panel().inspect().find(text: "Ask Watchtower"))
        XCTAssertThrowsError(try panel().inspect().find(text: "Help"))

        await ask("And this?")
        XCTAssertEqual(app.chatPanel, .help)
        XCTAssertFalse(app.isHelpChatShown)
        app.toggleHelpChat()
        app.toggleHelpChat()
        XCTAssertNil(app.chatPanel)

        // Over Chats ⌘/ goes to the chat there, so the help panel gives way.
        app.selectedDestination = .chat
        await ask("And that?")
        XCTAssertEqual(app.chatPanel, .help, "over Chats too")
        app.askWatchtower()
        XCTAssertNil(app.chatPanel)
    }

    func testAskAIAndLearnCardsShowTheWorkChatOverHelp() async throws {
        work.composer.draft = "Mine"
        await ask()
        help.composer.draft = "typed"

        let search = RecordingSearchModel(readers: .live(manager.dbPool))
        search.open()
        await search.settle()
        let view = RecordingSearchView(model: search, onOpenEvent: nil).environment(app)
        try view.inspect().find(button: "Ask AI").tap()
        XCTAssertEqual(app.chatPanel, .ask, "nothing to ask: the panel alone")
        XCTAssertEqual(work.composer.draft, "Mine")

        app.chatPanel = .help
        search.text = "launch"
        await search.settle()
        try view.inspect().find(button: "Ask AI").tap()
        XCTAssertEqual(app.chatPanel, .ask)
        XCTAssertEqual(work.composer.draft, "Mine\nFind in my meeting recordings: launch.")

        app.chatPanel = .help
        let card = LearnCard(id: "chat", title: "Chat", text: "Try it.", area: .communication, level: .basics, kind: .feature,
                             since: "0.1.0", action: "chat:What did I promise?")
        app.pressLearnPrimary(LearnPick(card: card, variant: .normal, requirementMet: true, seenHow: nil))
        XCTAssertEqual(app.chatPanel, .ask)
        XCTAssertTrue(work.composer.draft.hasSuffix("What did I promise?"))
        XCTAssertEqual(help.composer.draft, "typed")
        XCTAssertEqual(engine.turns.count, 1, "nothing is sent")
    }

    func testNavLinkAndTourCloseTheHelpPanel() async throws {
        await ask()
        app.openNavLink(NavLink.url("home"))
        XCTAssertEqual(app.selectedDestination, .home)
        XCTAssertNil(app.chatPanel)

        await ask()
        XCTAssertEqual(app.chatPanel, .help)
        app.openWelcomeTour()
        XCTAssertNil(app.chatPanel)
    }

    func testSourcesOpenInsideTheHelpPanel() async throws {
        let chat = await workChat(queued: ["Then this"])
        let mine = try await askAndFinish()
        let answer = try XCTUnwrap(help.messages.last)
        help.openSources(messageID: answer.id, sources: [ChatSource(kind: "web", title: "One", url: "https://example.com", ref: "web:1")])
        XCTAssertNil(help.inspectorMode, "no right panel")
        XCTAssertNoThrow(try panel().inspect().find(ChatSourcesPanelView.self))
        XCTAssertTrue(help.closeTopmost(), "Esc")
        XCTAssertThrowsError(try panel().inspect().find(ChatSourcesPanelView.self))
        XCTAssertFalse(help.closeTopmost())

        XCTAssertEqual(app.chatPanel, .help)
        XCTAssertEqual(app.selectedDestination, .targets)
        XCTAssertEqual(help.conversationID, mine)
        XCTAssertEqual(work.conversationID, chat)
        XCTAssertEqual(work.composer.queued.map(\.preview), ["Then this"])

        // The next question takes them away: its answer is in the feed.
        help.openSources(messageID: answer.id, sources: [ChatSource(kind: "web", title: "One", url: "https://example.com", ref: "web:1")])
        await ask("And this?")
        XCTAssertNil(help.sourcesPanel)
    }

    func testAnArtifactInHelpOpensInChats() async throws {
        for version in [nil, 1] {
            app.selectedDestination = .targets
            let chat = await workChat(queued: ["Then this"])
            let id = try await askAndFinish()
            help.openArtifact(key: "plan", version: version)
            XCTAssertEqual(app.selectedDestination, .chat)
            XCTAssertNil(app.chatPanel)
            XCTAssertTrue(work.isShowing(conversationID: id))
            XCTAssertEqual(work.artifactPanel?.key, "plan")
            XCTAssertEqual(work.inspectorMode, .artifacts)
            XCTAssertNil(help.artifactPanel)

            work.select(conversationID: chat)
            XCTAssertEqual(work.composer.draft, "Then this", "the work chat was left: its queue is in its box")
            XCTAssertTrue(work.composer.queued.isEmpty)
            engine.finish(chat)
        }
    }

    func testHelpNeverSavesTheRightPanelOpen() async throws {
        await ask()
        let id = try XCTUnwrap(help.conversationID)
        engine.write(":::artifact key=\"page\" kind=\"html\" title=\"Page\"\n<html>", in: id)
        await until("the artifact is being written") { self.help.messages.last?.text.isEmpty == false }
        help.feedChanged()
        XCTAssertNil(help.artifactPanel)
        XCTAssertFalse(help.isInspectorOpen)
        XCTAssertNil(help.inspectorMode)
        help.showInspector(.artifacts)
        XCTAssertNil(help.inspectorMode)

        for role in [ChatViewModel.Role.work, .help] {
            let next = ChatViewModel(client: engine, dbPool: manager.dbPool, provider: .claude, defaults: defaults, role: role)
            XCTAssertFalse(next.isInspectorOpen, "\(role)")
        }
        // And the other way round: the work chat's open panel is not help's.
        work.select(conversationID: id)
        work.showInspector(.sources)
        let next = ChatViewModel(client: engine, dbPool: manager.dbPool, provider: .claude, defaults: defaults, role: .help)
        XCTAssertFalse(next.isInspectorOpen)
    }

    func testOpenThePanelInHelpShowsTheBrowserInChats() async throws {
        let browser = try await BoundaryFixture(chat: true)
        defer { browser.end() }
        guard case let .chat(id) = browser.key else { return XCTFail("no chat") }
        manager = DatabaseManager(pool: browser.space.pool)
        engine.addChat("Sign in", id: id)
        try await note(id)
        app = try await launch()
        let panels = BrowserPanelCenter(host: browser.host)
        (work.browserPanels, help.browserPanels) = (panels, panels)
        await ask()
        XCTAssertEqual(help.conversationID, id)
        await until("the answer runs") { self.help.conversation.isTurnRunning }
        let turn = try XCTUnwrap(help.runningTurnID(conversationID: id))
        let args = #"{"hosts":["allowed.example.com"],"instance_key":"chat:\#(id)"}"#
        let card = try await browser.space.pool.write {
            try TestDatabase.insertAgentAction($0, tool: "browser_signin", argsJSON: args, conversationID: id, turnID: turn)
        }
        let action = AgentAction(id: card, tool: "browser_signin", argsJSON: args, conversationID: id, turnID: turn)
        XCTAssertNil(help.browserPanel)
        XCTAssertTrue(app.chatHoldsSessionCall(action))

        let shown = ChatUI.AgentActionCard(action: action, services: ChatThreadView(chatVM: help, ownerName: "Alex").approvals)
            .environment(\.chatUIStyle, DesignKitChatStyle())
        try shown.inspect().find(button: "Open the panel").tap()
        XCTAssertEqual(app.selectedDestination, .chat)
        XCTAssertNil(app.chatPanel)
        XCTAssertTrue(work.isShowing(conversationID: id))
        XCTAssertEqual(work.inspectorMode, .browser)
        await until("the card is in Chats") { self.work.actionFeed.rows.contains { $0.id == card && $0.isPending } }
        await until("its answer goes on") { self.work.conversation.isTurnRunning }
        XCTAssertTrue(work.isAwaited(action), "the agent still waits for it")
    }

    func testNewStartsAnotherHelpChat() async throws {
        await ask("One")
        let first = try XCTUnwrap(help.conversationID)
        await until("the answer runs") { self.help.isBusy }
        XCTAssertTrue(try isDisabled("New"), "off while an answer runs, as today")
        engine.finish(first)
        await until("it ended") { !self.help.isBusy }
        help.composer.draft = "typed"
        try press("New")
        XCTAssertTrue(help.isOnLanding)
        XCTAssertEqual(help.composer.draft, "typed")

        app.chatPanel = nil
        let second = try await askAndFinish("Two")
        XCTAssertNotEqual(second, first)
        XCTAssertEqual(help.composer.draft, "typed")
        let third = try await askAndFinish("Three")
        XCTAssertEqual(third, second, "the new one is the last one")
    }

    // MARK: - Open in Chats

    func testOpenInChatsTakesTheBoxAndTheQueueAlong() async throws {
        for isPickedInTheList in [false, true] {
            app.selectedDestination = .targets
            let chat = await workChat(queued: ["Then this"], draft: "Half a thought")
            await ask("One")
            let id = try XCTUnwrap(help.conversationID)
            await until("the answer runs") { self.help.conversation.isTurnRunning }
            await ask("Two")
            help.composer.draft = "typed"

            // Text the owner left in that chat's own box in Chats.
            work.select(conversationID: id)
            work.composer.draft = "There before"
            work.select(conversationID: chat)
            XCTAssertEqual(app.chatPanel, .help)

            if isPickedInTheList {
                app.selectedDestination = .chat
                app.chatPanelFollowsTab()
                XCTAssertEqual(app.chatPanel, .help, "Chats shows another chat")
                work.select(conversationID: id)
            } else {
                try press("Open in Chats")
                XCTAssertEqual(app.selectedDestination, .chat)
                XCTAssertEqual(app.chatPanelModel?.selectedConversationID, id)
            }
            XCTAssertNil(app.chatPanel)
            XCTAssertTrue(work.isShowing(conversationID: id))
            XCTAssertEqual(work.composer.draft, "There before\n\nTwo\n\ntyped")
            XCTAssertEqual(help.composer.draft, "")
            XCTAssertTrue(help.composer.queued.isEmpty)

            engine.finish(id)
            await rest()
            XCTAssertEqual(engine.turns(in: id), ["One"], "nothing goes by itself")
            work.select(conversationID: chat)
            XCTAssertTrue(work.composer.draft.hasPrefix("Then this\n\nHalf a thought"))
            engine.finish(chat)
            _ = engine.remove(id)
            await until("gone") { !self.help.list.conversations.contains { $0.id == id } }
        }
    }

    func testOpenInChatsIsOffBeforeTheFirstQuestion() async throws {
        engine.report(.unavailable)
        await until("out of reach") { self.help.conversation.reachability == .unavailable }
        await ask()
        XCTAssertTrue(try isDisabled("Open in Chats"))
        engine.report(.connected)
        await until("back") { self.help.conversation.reachability == .connected }
        await help.sendDraft(screen: nil)
        XCTAssertFalse(try isDisabled("Open in Chats"))
        app.chatPanel = .ask
        XCTAssertFalse(try isDisabled("Open in Chats"), "⌘/'s is not changed")
    }

    /// A panel left open overnight: Chats keeps the chat it was asked to open.
    func testAnOldHelpChatOpensInChatsToo() async throws {
        let id = try await askAndFinish()
        engine.now += 5 * ChatLandingPolicy.resumeWindow
        app.openHelpInChats()
        work.enterTab(rememberedConversationID: nil, lastViewedAt: nil, now: engine.now)
        XCTAssertTrue(work.isShowing(conversationID: id))
        work.enterTab(rememberedConversationID: nil, lastViewedAt: nil, now: engine.now)
        XCTAssertTrue(work.isOnLanding, "the next entry decides as always")
    }

    /// The owner's own Send is on its way while the chat moves to Chats: it is not in the box there twice.
    func testASendOnItsWayIsNotLeftInTheBoxInChats() async throws {
        let id = try await askAndFinish()
        let gate = HeldGate()
        engine.beforeTurn = { await gate.pass() }
        work.select(conversationID: id)
        work.composer.draft = "There before"
        help.composer.draft = "typed"
        let send = Task { await self.help.sendDraft() }
        await until("it is on its way") { gate.isHolding }
        app.openHelpInChats()
        XCTAssertEqual(work.composer.draft, "typed\n\nThere before", "kept until the engine took it")
        gate.release()
        await send.value
        XCTAssertEqual(engine.turns(in: id).last, "typed")
        XCTAssertEqual(work.composer.draft, "There before")
    }

    func testDeletingTheHelpChatClosesThePanelAndKeepsTheText() async throws {
        enum Way: CaseIterable { case deletedHere, onThePhone, archived }
        for way in Way.allCases {
            app.selectedDestination = .targets
            help.composer.draft = ""
            await ask("One")
            let id = try XCTUnwrap(help.conversationID)
            await until("the answer runs") { self.help.conversation.isTurnRunning }
            await ask("Two")
            help.composer.draft = "typed"
            await until("the list has it") { self.help.list.conversations.contains { $0.id == id } }
            var kept: HelpChatEngine.Chat?
            switch way {
            case .deletedHere: work.list.delete(id)
            case .onThePhone: kept = engine.remove(id)
            case .archived: await work.list.archive(id)
            }
            await until("\(way): the panel closes") { self.app.chatPanel == nil }
            XCTAssertTrue(help.isOnLanding, "\(way)")
            XCTAssertEqual(help.composer.draft, "Two\n\ntyped", "\(way)")

            guard way != .archived else { continue }
            // Undone while it is still answering.
            if way == .deletedHere { work.list.undo() } else { engine.restore(id, kept) }
            await until("it is back") { self.help.list.conversations.contains { $0.id == id } }
            await ask("Three")
            XCTAssertEqual(help.conversationID, id, "\(way), undone: that chat again")
            XCTAssertEqual(help.composer.draft, "Two\n\ntyped", "\(way)")
            XCTAssertEqual(help.composer.queued.map(\.preview), ["Three"], "\(way)")
            await until("the answer runs") { self.help.conversation.isTurnRunning }
            engine.finish(id)
            await until("it goes") { self.engine.asked(in: id).last == "Three" }
            engine.finish(id)
            app.newHelpChat()
        }
    }

    /// The list told of the chat before help showed it (the echo came later, or help opened it again after a relaunch), and
    /// next that it is gone.
    func testAHelpChatListedBeforeItIsShownClosesThePanelToo() async throws {
        let engine = try XCTUnwrap(engine)
        for isResumed in [false, true] {
            if isResumed {
                try await askAndFinish("Earlier")
                try await relaunch()
            }
            engine.beforeTurn = { engine.holdsList = true }
            await ask("One")
            let id = try XCTUnwrap(help.conversationID)
            await until("the list has it") { self.help.list.conversations.contains { $0.id == id } }
            await rest()
            engine.beforeTurn = {}
            engine.holdsList = false
            _ = engine.remove(id)
            await until("the panel closes") { self.app.chatPanel == nil }
            XCTAssertTrue(help.isOnLanding, "resumed: \(isResumed)")
        }
    }

    func testTheHelpChatOpenInChatsTakesTheQuestionThere() async throws {
        let id = try await askAndFinish("One")
        app.openHelpInChats()
        work.composer.draft = "typed"
        await ask("Two")
        XCTAssertNil(app.chatPanel, "one view of a chat at a time")
        // It waits in the queue while Chats has not read the chat it just opened.
        await until("it goes") { self.engine.turns(in: id) == ["One", "Two"] && self.engine.isAnswering(id) }
        XCTAssertEqual(work.composer.draft, "typed")
        XCTAssertEqual(engine.turns.last?.screenContext, app.currentScreenContext().block)

        // Another tab: the panel again.
        engine.finish(id)
        app.selectedDestination = .targets
        await ask("Three")
        XCTAssertEqual(app.chatPanel, .help)
        XCTAssertEqual(help.conversationID, id)
    }

    /// A question pressed over the help chat in Chats while a Send there is on its way never goes to the chat the owner
    /// opens next: it is in the left chat's box, like any queued message.
    func testAQuestionBehindASendInChatsStaysInItsChat() async throws {
        for isNew in [false, true] {
            app.selectedDestination = .targets
            engine.beforeTurn = {}
            let other = engine.addChat("Quarter plan")
            let id = try await askAndFinish("One")
            app.openHelpInChats()
            let gate = HeldGate()
            engine.beforeTurn = { await gate.pass() }
            work.composer.draft = "typed"
            let send = Task { await self.work.sendDraft() }
            await until("it is on its way") { gate.isHolding }
            let press = Task { await self.ask("Two") }
            await rest()
            if isNew { work.showLanding() } else { work.select(conversationID: other) }
            gate.release()
            await send.value
            await press.value
            await rest()
            XCTAssertEqual(engine.asked(in: other), ["Quarter plan"])
            XCTAssertEqual(work.isOnLanding, isNew)
            XCTAssertEqual(work.composer.draft, "")
            XCTAssertEqual(engine.asked(in: id).last, "typed")
            work.select(conversationID: id)
            XCTAssertEqual(work.composer.draft, "Two")
            engine.finish(id)
            await until("it ended") { !self.work.isBusy }
            work.composer.draft = ""
            work.showLanding()
            app.newHelpChat()
        }
    }

    /// A file belongs to the chat it was attached in: it waits in that chat's box in Chats.
    func testFilesInTheHelpBoxStayWithTheirChat() async throws {
        let id = try await askAndFinish("One")
        let file = ChatComposerAttachment(id: 5, name: "plan.pdf")
        help.composer.absorb(ChatComposerDraft(text: "typed", attachments: [file]))
        engine.now += ChatLandingPolicy.resumeWindow
        await ask("Two")
        XCTAssertNotEqual(help.conversationID, id)
        XCTAssertEqual(help.composer.draft, "typed")
        XCTAssertTrue(help.composer.attachments.isEmpty)
        work.select(conversationID: id)
        XCTAssertEqual(work.composer.attachments, [file])
        XCTAssertEqual(work.composer.draft, "")

        // Deleted and undone: the next question brings the chat and its file back.
        let second = try XCTUnwrap(help.conversationID)
        engine.finish(second)
        await until("it ended") { !self.help.isBusy }
        help.composer.absorb(ChatComposerDraft(attachments: [file]))
        work.list.delete(second)
        XCTAssertTrue(help.isOnLanding)
        work.list.undo()
        await ask("Three")
        XCTAssertEqual(help.conversationID, second)
        XCTAssertEqual(help.composer.attachments, [file])
    }

    /// What the owner opened between the press and the question's way is not covered.
    func testAQuestionOnItsWayDoesNotCoverWhatTheOwnerOpened() async throws {
        let first = Task { await self.ask("One") }
        let tour = Task { self.app.openWelcomeTour() }
        await tour.value
        try XCTSkipUnless(app.isWelcomeTourShown)
        await first.value
        XCTAssertNil(app.chatPanel, "nothing opens behind the tour")
        XCTAssertEqual(engine.turns.map(\.text), ["One"])
        app.closeWelcomeTour(dontShowAgain: false)

        let second = Task { await self.ask("Two") }
        let commandSlash = Task { self.app.toggleHelpChat() }
        await commandSlash.value
        await second.value
        XCTAssertEqual(app.chatPanel, .ask)
        XCTAssertEqual(help.composer.queued.map(\.preview), ["Two"], "it went to the help chat")

        // Over ⌘/'s panel at the press, help takes its place as always.
        await ask("Three")
        XCTAssertEqual(app.chatPanel, .help)
    }

    /// A nav link to Chats, which shows the help chat: what was not sent comes along, and no hidden queue is left.
    func testANavLinkToTheHelpChatInChatsTakesTheBoxAlong() async throws {
        await ask("One")
        let id = try XCTUnwrap(help.conversationID)
        await until("the answer runs") { self.help.conversation.isTurnRunning }
        work.select(conversationID: id)
        await ask("Two")
        help.composer.draft = "typed"
        app.openNavLink(NavLink.url("chat"))
        XCTAssertEqual(app.selectedDestination, .chat)
        XCTAssertNil(app.chatPanel)
        XCTAssertEqual(work.composer.draft, "Two\n\ntyped")
        XCTAssertTrue(help.composer.queued.isEmpty)
        engine.finish(id)
        await rest()
        XCTAssertEqual(engine.asked(in: id), ["One"])
    }

    /// An expanded right panel covers the chat in Chats: a question sent there brings the chat back.
    func testAQuestionToTheHelpChatInChatsClosesTheExpandedPanel() async throws {
        let id = try await askAndFinish("One")
        help.openArtifact(key: "plan")
        XCTAssertTrue(work.isShowing(conversationID: id))
        work.toggleInspectorExpanded()
        XCTAssertTrue(work.isInspectorExpanded)
        await ask("Two")
        await until("it goes") { self.engine.asked(in: id) == ["One", "Two"] }
        XCTAssertNil(app.chatPanel)
        XCTAssertFalse(work.isInspectorExpanded)
        XCTAssertEqual(work.inspectorMode, .artifacts, "the panel is beside the chat")
    }

    // MARK: - Read in the guide

    func testNotSignedInShowsReadInTheGuide() async throws {
        var opened: [URL] = []
        app.helpChat.openURL = { opened.append($0) }
        func link(under reply: ChatFeed.Message) throws -> InspectableView<ViewType.Button>? {
            guard let shown = ChatThreadView(chatVM: help, ownerName: "Alex").messageAccessory(reply) else { return nil }
            return try shown.environment(app).inspect().find(button: "Read in the guide")
        }
        /// The link under the newest reply once it ended with `code`.
        func linkAfter(_ code: String) async throws -> InspectableView<ViewType.Button>? {
            await until("the answer runs") { self.help.conversation.isTurnRunning }
            engine.finish(try XCTUnwrap(help.conversationID), code: code)
            await until("the error is read") { !self.help.conversation.isTurnRunning && self.help.messages.last?.errorCode == code }
            return try link(under: XCTUnwrap(help.messages.last))
        }
        for (code, isShown) in [("auth", true), ("provider_unavailable", true), ("rate_limit", false)] {
            await ask()
            let link = try await linkAfter(code)
            XCTAssertEqual(link != nil, isShown, code)
            try link?.tap()
        }
        XCTAssertEqual(opened, Array(repeating: GuideLinks.url(path: "features/targets.md", anchor: "why-use-it"), count: 2))
        await ask(guide: nil)
        let typed = try await linkAfter("auth")
        XCTAssertNil(typed, "a typed question has no section")

        // One that waited behind an answer, and then the same chat in Chats.
        await ask("One", guide: nil)
        await until("the answer runs") { self.help.conversation.isTurnRunning }
        await ask("Two")
        let id = try XCTUnwrap(help.conversationID)
        engine.finish(id)
        await until("it goes") { self.engine.turns(in: id).last == "Two" }
        let queued = try await linkAfter("auth")
        XCTAssertNotNil(queued)
        let reply = try XCTUnwrap(help.messages.last)
        app.openHelpInChats()
        await until("Chats has it") { self.work.messages.last?.id == reply.id }
        XCTAssertNotNil(ChatThreadView(chatVM: work, ownerName: "Alex").messageAccessory(reply))

        try await relaunch()
        await ask("Three", guide: nil)
        await until("the chat is read") { self.help.messages.contains { $0.id == reply.id } }
        XCTAssertNil(try link(under: reply), "gone after a restart")
    }
}

/// A chat clock whose sleeps never end by themselves.
private struct NoSleep: ChatUIClock {
    func sleep(for duration: Duration) async throws { try await Task.sleep(for: .seconds(1_000_000)) }
}

private extension Sequence where Element: Hashable {
    func uniqued() -> [Element] {
        var seen: Set<Element> = []
        return filter { seen.insert($0).inserted }
    }
}
