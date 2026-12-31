import AppKit
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest

/// "What matters to you" in the Inbox's Tune panel (spec
/// 2026-12-30-inbox-setup-mac, E, G, C102, D102): the row, the setup in the
/// chat's place, and the way back. Sample data only.
@MainActor
final class InboxTuneSetupTests: XCTestCase {
    private typealias Sample = InboxSetupSample

    private static let saved = [Sample.colleague.saved("k1"), Sample.tickets.saved("k2"), Sample.release.saved("k3")]
    /// Made from Important earlier.
    private static let kept = Sample.rule("Messages to you from Colleague B", key: "k9", origin: "guess", senders: ["1:U2"])
    private static let suite = "InboxTuneSetupTests"
    private var pool: DatabasePool!
    private var path = ""
    private var chats: [InboxTuningChat] = []

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
    }

    override func tearDown() {
        chats.forEach { $0.close() }
        chats = []
        InboxTuneShotFixtures.cleanUp()
        UserDefaults.standard.removeObject(forKey: InboxFreshStartClosed.key(dbPath: path))
        UserDefaults().removePersistentDomain(forName: Self.suite)
        pool = nil
        TestDatabase.cleanup(path: path)
    }

    // MARK: - The row

    func testRowStates() async throws {
        let unreadableRule = Sample.rule("Reactions in #release", key: "k4", action: "fold", unreadable: true)
        let cases: [(state: String, rules: [InboxRule], text: String, button: String)] = [
            ("rules", Self.saved, "2 on top, 1 folded", "Edit"),
            ("rules", [], "No rules", "Edit"),
            ("rules", [unreadableRule], "No rules", "Edit"),
            ("new", [], "Not set up yet", "Set Up"),
            ("skipped", [], "Not set up yet", "Set Up"),
            // Rules that are in force are said to be, whatever the state is.
            ("skipped", Self.saved, "2 on top, 1 folded", "Edit")
        ]
        for (state, rules, text, button) in cases {
            let sample = Sample(state: state, rules: rules)
            XCTAssertEqual(InboxTuneSetupRowState.of(sample.model), .loading)
            XCTAssertThrowsError(try row(sample.model).inspect().find(ViewType.Button.self), "nothing is known yet")
            await sample.model.load()
            var opened = 0
            let sut = row(sample.model) { opened += 1 }
            XCTAssertEqual(try texts(sut).first, "What matters to you")
            XCTAssertTrue(try texts(sut).contains(text), "\(state), \(rules.count) rules")
            try sut.inspect().find(button: button).tap()
            XCTAssertEqual(opened, 1, button)
        }
    }

    func testAnUnreadableSetupIsReadAgainFromTheRow() async throws {
        let sample = Sample(state: "rules", rules: Self.saved)
        sample.tower.getError = TowerWriteError(Sample.down)
        await sample.model.load()
        var opened = 0
        let sut = row(sample.model) { opened += 1 }
        XCTAssertTrue(try texts(sut).contains("Couldn't read the setup"))
        sample.tower.getError = nil
        try sut.inspect().find(button: "Try Again").tap()
        try await wait { InboxTuneSetupRowState.of(sample.model) == .summary("2 on top, 1 folded") }
        XCTAssertEqual(opened, 0, "it reads, and opens nothing")
    }

    /// Reading again would not help; the setup's screen offers Start Over.
    func testDamagedWordsAreOpenedNotReadAgain() async throws {
        let sample = Sample(state: "rules", rules: Self.saved)
        sample.store.row = .damaged
        await sample.model.load()
        XCTAssertEqual(InboxTuneSetupRowState.of(sample.model), .summary("2 on top, 1 folded"))
        let tune = try await tune(sample.model)
        try tune.press("Edit")
        try await wait { tune.isOpen && sample.model.screen == .damaged }
        XCTAssertNoThrow(try tune.host.inspect().find(button: "Start Over"))
    }

    func testThePanelHasNoRowWithoutASetup() async throws {
        let without = try await tune(nil)
        XCTAssertNoThrow(try without.host.inspect().find(InboxTuningPanel.self))
        XCTAssertThrowsError(try without.host.inspect().find(InboxTuneSetupRow.self))
        let sample = try await set()
        let with = try await tune(sample.model)
        let shown = try texts(with.host)
        let title = try XCTUnwrap(shown.firstIndex(of: "Tune Inbox"))
        let row = try XCTUnwrap(shown.firstIndex(of: "What matters to you"))
        XCTAssertLessThan(title, row)
    }

    /// The setup does not depend on the chat.
    func testTheRowIsThereWithoutTheChat() async throws {
        struct NoChat: Error {}
        let sample = try await set()
        let tune = try await tune(sample.model, loads: false)
        XCTAssertTrue(try texts(tune.host).contains("2 on top, 1 folded"), "the chat is loading")
        await tune.loader.load(folderID: 1) { _ in throw NoChat() }
        XCTAssertNoThrow(try tune.host.inspect().find(button: "Retry"))
        try tune.press("Edit")
        try await wait { tune.isOpen && sample.model.screen == .check }
        XCTAssertTrue(try texts(tune.host).contains("This is how I understood you"))
        tune.isOpen = false
        XCTAssertNoThrow(try tune.host.inspect().find(button: "Retry"))

        let without = try await self.tune(nil, loads: false)
        XCTAssertThrowsError(try without.host.inspect().find(InboxTuneSetupRow.self))
    }

    /// The tab and Tune show one model: a second reader changes nothing on
    /// the screen and starts no call.
    func testThePanelReadsTheSetupAsItAppears() async throws {
        let sample = Sample(state: "rules", rules: Self.saved)
        let window = window(TuneBox(tune: try await tune(sample.model, loads: false)))
        defer { window.close() }
        try await wait { InboxTuneSetupRowState.of(sample.model) == .summary("2 on top, 1 folded") }
        XCTAssertEqual(sample.tower.reads, 1)

        let busy = Sample()
        await busy.model.load()
        busy.draft.hangs = true
        busy.model.words = Sample.words
        busy.model.setUp()
        let other = self.window(TuneBox(tune: try await tune(busy.model, loads: false)))
        defer { other.close() }
        try await wait { busy.tower.reads == 2 }
        try await wait { busy.draft.words == [Sample.words] }
        XCTAssertEqual(busy.model.screen, .drafting)
        XCTAssertEqual(busy.model.words, Sample.words)
    }

    // MARK: - Edit

    func testEditOpensTheSavedRules() async throws {
        let sample = try await set()
        let tune = try await tune(sample.model)
        sample.tower.setup.rules = Array(Self.saved.prefix(1)) // changed elsewhere since
        try tune.press("Edit")
        try await wait { tune.isOpen && sample.model.screen == .check }
        let shown = try texts(tune.host)
        XCTAssertTrue(shown.contains("What matters to you"))
        XCTAssertTrue(shown.contains("This is how I understood you"))
        XCTAssertTrue(shown.contains(Sample.colleague.label))
        XCTAssertFalse(shown.contains(Sample.tickets.label), "the rules as they are now")
        XCTAssertFalse(shown.contains("Tune Inbox"), "in the chat's place")
        XCTAssertNoThrow(try tune.host.inspect().find(viewWithAccessibilityLabel: "Back"))
        XCTAssertNoThrow(try tune.host.inspect().find(viewWithAccessibilityLabel: "Close"))
        XCTAssertEqual(sample.tower.saves.count, 0)
    }

    func testNewDraftInTuneChangesTheShownListOnly() async throws {
        let sample = try await set(rules: [Sample.release.saved("k3"), Self.kept])
        let tune = try await opened(sample)
        try tune.press("Edit My Words")
        sample.model.words = Sample.words
        sample.draft.answer = .success(.init(rules: [Sample.colleague, Sample.tickets], wishes: []))
        try tune.press("Set Up Inbox")
        try await wait { sample.model.screen == .check }
        XCTAssertEqual(try shownRules(tune), [Sample.colleague.label, Sample.tickets.label, Self.kept.label])
        XCTAssertEqual(sample.model.savedRules.map(\.key), ["k3", "k9"], "until Looks Right")
        XCTAssertEqual(InboxTuneSetupRowState.of(sample.model), .summary("1 on top, 1 folded"))
        XCTAssertEqual(sample.tower.saves.count, 0)
        try tune.press("Looks Right")
        try await wait { sample.tower.saves.count == 1 }
        XCTAssertEqual(sample.tower.setup.rules.map(\.label), [Sample.colleague.label, Sample.tickets.label, Self.kept.label])
    }

    // MARK: - The way back

    func testBackGoesOneStep() async throws {
        let sample = try await set()
        let tune = try await opened(sample)
        try tune.press("Edit My Words")
        sample.model.words = Sample.words
        sample.draft.answer = .success(.init(rules: [Sample.tickets], wishes: []))
        try tune.press("Set Up Inbox")
        try await wait { sample.model.screen == .check }
        try tune.press("Edit My Words")
        XCTAssertEqual(sample.model.screen, .words)

        try tune.back()
        XCTAssertTrue(tune.isOpen)
        XCTAssertEqual(sample.model.screen, .check, "from the words to the rules")
        XCTAssertEqual(sample.model.rules.map(\.label), [Sample.tickets.label])
        XCTAssertEqual(sample.draft.words.count, 1, "without a new call")

        try tune.back()
        XCTAssertFalse(tune.isOpen, "from the rules to the chat")
        XCTAssertEqual(tune.closes, 0, "Tune itself stays open")
        XCTAssertNoThrow(try tune.host.inspect().find(InboxTuningPanel.self))
        XCTAssertEqual(sample.model.rules, Self.saved, "the list not saved is gone")
        XCTAssertEqual(sample.model.words, Sample.words)
        XCTAssertEqual(sample.tower.saves.count, 0)
    }

    func testBackFromWordsWithoutRulesIsTheChat() async throws {
        let sample = Sample()
        await sample.model.load()
        let tune = try await tune(sample.model)
        try tune.press("Set Up")
        try await wait { tune.isOpen && sample.model.screen == .words }
        try tune.back()
        XCTAssertFalse(tune.isOpen)
    }

    /// ✕ closes Tune, and a list not saved waits as it does behind another tab.
    func testCloseKeepsTheListNotSaved() async throws {
        let sample = try await set()
        let tune = try await opened(sample)
        try tune.press("Remove")
        try tune.close()
        XCTAssertEqual(tune.closes, 1)
        XCTAssertEqual(sample.model.rules, Array(Self.saved.dropFirst()))
        let again = try await opened(sample)
        XCTAssertEqual(try shownRules(again), Self.saved.dropFirst().map(\.label))
    }

    func testBackDuringTheCallKeepsIt() async throws {
        for ends in ["back", "close"] {
            let sample = try await set()
            let tune = try await opened(sample)
            try tune.press("Edit My Words")
            sample.model.words = Sample.words
            sample.draft.hangs = true
            try tune.press("Set Up Inbox")
            try await wait { sample.draft.words.count == 1 }
            if ends == "back" {
                try tune.back()
                XCTAssertFalse(tune.isOpen)
            } else {
                try tune.close()
                XCTAssertEqual(tune.closes, 1)
                tune.isOpen = false
            }
            XCTAssertEqual(sample.model.screen, .drafting, ends)
            XCTAssertEqual(InboxTuneSetupRowState.of(sample.model), .summary("2 on top, 1 folded"))
            try tune.press("Edit")
            try await wait { tune.isOpen }
            XCTAssertEqual(sample.model.screen, .drafting, ends)
            XCTAssertTrue(try texts(tune.host).contains("Making your rules…"))
            XCTAssertEqual(sample.draft.words.count, 1, "the same call")
            sample.model.stop()
        }
    }

    /// The setup stands in front of the chat, which is not made again.
    func testTheChatAndItsDraftStayBehindTheSetup() async throws {
        let sample = try await set()
        sample.model.words = Sample.words
        let tune = try await tune(sample.model, loads: false)
        let chat = try XCTUnwrap(tune.chat)
        let draft = "Make the brief quieter"
        chat.engine.draft = draft
        let window = window(TuneBox(tune: tune))
        defer { window.close() }
        try await wait { self.fields(in: window) == [draft] }
        tune.isOpen = true
        await sample.model.openWords()
        try await wait { self.fields(in: window) == [Sample.words] }
        tune.isOpen = false
        try await wait { self.fields(in: window) == [draft] }
        XCTAssertTrue(tune.loader.chat === chat, "not closed")
        XCTAssertEqual(tune.made, 1)
    }

    // MARK: - Looks Right

    func testLooksRightReturnsToTheChat() async throws {
        let sample = try await set()
        let tune = try await opened(sample)
        try tune.press("Remove")
        try tune.press("Looks Right")
        try await wait { !tune.isOpen }
        XCTAssertEqual(tune.saves, 1)
        XCTAssertEqual(tune.closes, 0)
        XCTAssertTrue(try texts(tune.host).contains("1 on top, 1 folded"))
        XCTAssertNoThrow(try tune.host.inspect().find(InboxTuningPanel.self))
    }

    func testARefusedLooksRightStaysInTune() async throws {
        let sample = try await set()
        let tune = try await opened(sample)
        sample.changeElsewhere(rules: [Sample.tickets.saved("k2")])
        try tune.press("Looks Right")
        try await wait { sample.model.changedLine != nil }
        XCTAssertTrue(tune.isOpen)
        XCTAssertEqual(tune.saves, 0)
        XCTAssertTrue(try texts(tune.host).contains("The rules changed meanwhile. Look again."))
        XCTAssertFalse(sample.model.wasRefused)
    }

    func testNoSkipInTune() async throws {
        for screen in [Sample.Screen.empty, .words, .failed, .wordsChanged] {
            let tune = try await tune(try await Sample.on(screen).model)
            tune.isOpen = true
            XCTAssertFalse(try texts(tune.host).contains { $0.hasPrefix("Just show") }, "\(screen)")
        }
    }

    /// The setup was open in Tune too when it was finished over the whole tab.
    func testASaveOverTheTabClosesTheSetupInTune() async throws {
        for (screen, button) in [(Sample.Screen.check, "Looks Right"), (.words, "Just show what waits for me")] {
            let sample = try await Sample.on(screen)
            let (app, vm) = try await inbox(sample, state: "new")
            app.openInboxByItself()
            let window = window(Tab(app: app, vm: vm, tuneOpen: true, tuneSetupOpen: true))
            defer { window.close() }
            try press(button, in: window)
            try await wait { sample.tower.saves.count == 1 && sample.model.isDone }
            try await wait { self.fields(in: window).isEmpty }
            XCTAssertNil(find("Back", in: window), "\(button): the chat is back")
            XCTAssertEqual(fields(in: window), [], button)
        }
    }

    /// Another card, a filter and the "?" card's sheet replace Tune, and the
    /// setup with it: opened again, Tune starts at its chat.
    func testWhatReplacesTuneClosesTheSetup() async throws {
        let ways: [(name: String, go: (ActionStripViewModel, Box) -> Void)] = [
            ("a card", { vm, _ in _ = vm.selectListEntryNow(nil, byOwner: true) }),
            ("a filter", { vm, _ in vm.setListFilter(.needsApproval) }),
            ("the sheet", { _, box in box.sheets += 1 })
        ]
        for way in ways {
            let sample = try await set()
            let (app, vm) = try await inbox(sample, state: "rules")
            let box = Box()
            let window = window(Tab(app: app, vm: vm, box: box, tuneOpen: true, tuneSetupOpen: true))
            defer { window.close() }
            XCTAssertNotNil(find("Back", in: window), way.name)
            way.go(vm, box)
            XCTAssertNil(find("Back", in: window), way.name)
            try press("Tune", in: window)
            XCTAssertNotNil(find("Edit, What matters to you", in: window), way.name)
            XCTAssertNil(find("Back", in: window), way.name)
        }
    }

    /// The Inbox was opened by itself before its feed came, and the owner has
    /// opened something meanwhile: the feed's "new" does not take it away.
    func testALateFeedClosesNothingTheOwnerOpened() async throws {
        let ways: [(name: String, go: (NSWindow, ActionStripViewModel, Box) throws -> Void)] = [
            ("nothing", { _, _, _ in }),
            ("Tune", { window, _, _ in try self.press("Tune", in: window) }),
            // Learned Rules opens the same way.
            ("a pane", { _, _, box in box.sheets += 1 }),
            ("a card", { _, vm, _ in _ = vm.selectListEntryNow(nil, byOwner: true) }),
            ("a filter", { _, vm, _ in vm.setListFilter(.needsApproval) })
        ]
        for way in ways {
            let sample = Sample(state: "new", rules: [])
            await sample.model.load()
            let (app, vm) = try await inbox(sample, state: nil)
            app.pickedDestination = .inbox
            let box = Box()
            let window = window(Tab(app: app, vm: vm, box: box))
            defer { window.close() }
            settle(window)
            try way.go(window, vm, box)
            settle(window)

            try await follow(vm, state: "new")
            settle(window)
            XCTAssertEqual(app.inboxSetup.showsSetup(vm.towerFeed), way.name == "nothing", way.name)
            if way.name == "Tune" { XCTAssertNotNil(find("Set Up, What matters to you", in: window), "Tune is still open") }

            app.pickedDestination = .inbox
            settle(window)
            XCTAssertTrue(app.inboxSetup.showsSetup(vm.towerFeed), "\(way.name): the menu again")
        }
    }

    // MARK: - A phrase still being composed

    /// Edit, the line's Set Up and another chat's words take the chat's field
    /// away.
    func testThePhraseInTheChatsFieldIsKept() async throws {
        let edit = "Edit, What matters to you"
        for (state, button) in [("rules", edit), ("new", "Set Up"), ("rules", nil)] {
            let sample = Sample(state: state, rules: state == "rules" ? Self.saved : [])
            await sample.model.load()
            let (app, vm) = try await inbox(sample, state: state)
            app.selectedDestination = .inbox
            let chat = try await InboxTuneShotFixtures.chat(pool)
            chats.append(chat)
            chat.engine.draft = "Make the brief"
            let window = window(Tab(app: app, vm: vm, chat: chat, tuneOpen: true))
            defer { window.close() }
            try await wait { self.fields(in: window) == ["Make the brief"] }
            // The list takes the keyboard as it first appears.
            XCTAssertNotNil(find(button ?? edit, in: window))
            try compose(" quieter", in: window)
            XCTAssertEqual(chat.engine.draft, "Make the brief", "the chat does not have the phrase yet")
            if let button { try press(button, in: window) } else { app.receiveInboxSetup(words: "less of #release") }
            XCTAssertEqual(chat.engine.draft, "Make the brief quieter", button ?? "words")
        }
    }

    func testWordsFromAChatKeepThePhraseInTheSetupsField() async throws {
        let sample = try await set()
        let (app, vm) = try await inbox(sample, state: "rules")
        app.receiveInboxSetup(words: "less of")
        let window = window(Tab(app: app, vm: vm))
        defer { window.close() }
        try await wait { self.fields(in: window) == ["less of"] }
        try compose(" #release", in: window)
        app.receiveInboxSetup(words: "and DEMO-12")
        XCTAssertEqual(sample.model.words, "less of #release\nand DEMO-12")
        try await wait { self.fields(in: window) == ["less of #release\nand DEMO-12"] }
    }

    // MARK: - Words from a chat

    func testTuneRequestOpensTheEditor() async throws {
        for isBefore in [true, false] {
            let (app, vm, sample) = try await setUpApp()
            if isBefore { app.receiveInboxSetup(words: "less of #release") }
            let window = window(Tab(app: app, vm: vm))
            defer { window.close() }
            if !isBefore {
                XCTAssertEqual(fields(in: window), [])
                app.receiveInboxSetup(words: "less of #release")
            }
            try await wait { self.fields(in: window) == ["less of #release"] }
            XCTAssertEqual(sample.model.screen, .words)
            XCTAssertEqual(sample.tower.saves.count, 0)
            XCTAssertEqual(sample.draft.words, [])
            XCTAssertTrue(sample.model.backFromWords(), "‹ goes to the rules")
            XCTAssertEqual(sample.model.rules, Self.saved)

            // Another tab and back: the request was followed once.
            window.contentView = NSHostingView(rootView: Tab(app: app, vm: vm))
            for _ in 0..<50 {
                XCTAssertEqual(fields(in: window), [])
                await Task.yield()
            }
        }
    }

    /// The words are the ones the owner is on already: the field stays.
    func testASecondRequestLeavesTheOpenFieldAlone() async throws {
        let (app, vm, sample) = try await setUpApp()
        app.receiveInboxSetup(words: "less of #release")
        let window = window(Tab(app: app, vm: vm))
        defer { window.close() }
        try await wait { self.fields(in: window) == ["less of #release"] }
        let field = try XCTUnwrap(textViews(in: window).first)
        let reads = sample.tower.reads
        app.receiveInboxSetup(words: "and DEMO-12")
        try await wait { self.fields(in: window) == ["less of #release\nand DEMO-12"] }
        for _ in 0..<50 { await Task.yield() }
        XCTAssertTrue(textViews(in: window).first === field)
        XCTAssertEqual(sample.tower.reads, reads)
    }

    /// The owner has not had the saved rules on the screen: none is replaced.
    func testADraftFromAChatsWordsKeepsTheRulesNotShown() async throws {
        let sample = try await set()
        sample.model.receive(words: "less of #release")
        await sample.model.openWords()
        XCTAssertEqual(sample.model.screen, .words)
        sample.draft.answer = .success(.init(rules: [Self.kept.saved("")], wishes: []))
        sample.model.setUp()
        try await wait { sample.model.screen == .check }
        XCTAssertEqual(sample.model.rules.map(\.label), [Self.kept.label] + Self.saved.map(\.label))
    }

    func testARefusalNotToldYetIsOnTheWordsToo() async throws {
        let sample = try await set()
        await sample.model.openEdit()
        sample.changeElsewhere(rules: [Sample.tickets.saved("k2")])
        await sample.model.looksRight(in: .tune)
        sample.model.receive(words: "less of #release")
        await sample.model.openWords()
        XCTAssertEqual(sample.model.screen, .words)
        let shown = try texts(InboxSetupView(model: sample.model, place: .tune))
        XCTAssertTrue(shown.contains("The rules changed meanwhile. Look again."))
    }

    func testARequestIsTakenOnceAndNotByAnotherDatabase() async throws {
        let (app, _, _) = try await setUpApp()
        app.receiveInboxSetup(words: "less of #release")
        let tab = try ActionStripView().environment(app).inspect().find(ActionStripActionsView.self).actualView()
        XCTAssertEqual(tab.tuneRequests, 1)
        XCTAssertTrue(tab.takeTuneRequest())
        XCTAssertFalse(tab.takeTuneRequest())
        app.receiveInboxSetup(words: "and DEMO-12")
        app.inboxSetup.attach(Sample(state: "rules").model)
        XCTAssertFalse(app.inboxSetup.takeTuneRequest(), "its words are the other one's")
    }

    // MARK: - Helpers

    private func row(_ model: InboxSetupViewModel, onOpen: @escaping () -> Void = {}) -> InboxTuneSetupRow {
        InboxTuneSetupRow(model: model, onOpen: onOpen)
    }

    /// The Inbox set up with `rules`, read once.
    private func set(rules: [InboxRule]? = nil) async throws -> Sample {
        let sample = Sample(state: "rules", rules: rules ?? Self.saved)
        await sample.model.load()
        return sample
    }

    /// Tune open on its chat; one in a window loads that chat itself.
    private func tune(_ model: InboxSetupViewModel?, loads: Bool = true) async throws -> Tune {
        let chat = try await InboxTuneShotFixtures.chat(pool)
        chats.append(chat)
        let tune = Tune(model: model, chat: chat, vm: ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner()))
        if loads { await tune.loader.load(folderID: 1, makeChat: tune.host.makeChat) }
        return tune
    }

    /// Edit pressed, the rules on the screen.
    private func opened(_ sample: Sample) async throws -> Tune {
        let tune = try await tune(sample.model)
        try tune.press("Edit")
        try await wait { tune.isOpen && sample.model.screen == .check }
        return tune
    }

    private func setUpApp() async throws -> (AppState, ActionStripViewModel, Sample) {
        let sample = try await set()
        let (app, vm) = try await inbox(sample, state: "rules")
        return (app, vm, sample)
    }

    /// The app's Inbox with `sample` as its setup and a feed that says `state`;
    /// nil: no feed yet.
    private func inbox(_ sample: Sample, state: String?) async throws -> (AppState, ActionStripViewModel) {
        let app = AppState.isolated()
        app.initActionStrip(dbPool: pool, cliRunner: FakeCLIRunner(),
                            defaults: try XCTUnwrap(UserDefaults(suiteName: Self.suite)))
        app.inboxSetup.attach(sample.model)
        let vm = try XCTUnwrap(app.actionStripViewModel)
        if let state { try await follow(vm, state: state) }
        return (app, vm)
    }

    private func follow(_ vm: ActionStripViewModel, state: String) async throws {
        var feed = InboxListFeeds.feed(folders: [InboxListFeeds.root], cards: [])
        feed.setup = FeedSetup(state: state, freshStart: "none", freshStartAt: 0, freshStartError: "", waiting: 0)
        await vm.follow(try FeedCaseTransport.serving(feed, pool: pool))
    }

    private func shownRules(_ tune: Tune) throws -> [String] {
        let labels = Set((Self.saved + [Self.kept]).map(\.label))
        // `ViewThatFits` holds the list twice.
        let all = try texts(tune.host).filter(labels.contains)
        return all.enumerated().filter { all.firstIndex(of: $1) == $0 }.map(\.element)
    }

    private func texts(_ view: some View) throws -> [String] {
        try view.inspect().findAll(ViewType.Text.self).map { try $0.string() }
    }

    /// In a window that is never put on screen.
    private func window(_ view: some View) -> NSWindow {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 900, height: 600), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = NSHostingView(rootView: view.environment(AppState.isolated()))
        window.contentView?.layoutSubtreeIfNeeded()
        return window
    }

    private func textViews(in window: NSWindow) -> [NSTextView] {
        func all(_ view: NSView) -> [NSTextView] {
            (view as? NSTextView).map { [$0] } ?? view.subviews.flatMap(all)
        }
        window.contentView?.layoutSubtreeIfNeeded()
        return window.contentView.map(all) ?? []
    }

    /// What the fields on the screen hold: the setup's or the chat's.
    private func fields(in window: NSWindow) -> [String] {
        textViews(in: window).filter(\.isEditable).map(\.string)
    }

    private func compose(_ phrase: String, in window: NSWindow) throws {
        let field = try XCTUnwrap(textViews(in: window).first(where: \.isEditable))
        XCTAssertTrue(window.makeFirstResponder(field))
        field.setSelectedRange(NSRange(location: field.string.utf16.count, length: 0))
        field.setMarkedText(phrase, selectedRange: NSRange(location: phrase.utf16.count, length: 0),
                            replacementRange: NSRange(location: NSNotFound, length: 0))
        XCTAssertTrue(field.hasMarkedText())
    }

    private func press(_ label: String, in window: NSWindow) throws {
        XCTAssertEqual(try XCTUnwrap(find(label, in: window), label).accessibilityPerformPress?(), true)
        settle(window)
    }

    /// The button with this accessibility label. SwiftUI builds that tree only
    /// for an assistive client.
    private func find(_ label: String, in window: NSWindow) -> AnyObject? {
        func assistiveClient(_ isOn: Bool) {
            (NSApplication.shared as AnyObject).accessibilitySetValue?(
                isOn, forAttribute: NSAccessibility.Attribute(rawValue: "AXEnhancedUserInterface"))
        }
        func find(_ element: AnyObject) -> AnyObject? {
            if element.accessibilityRole?() == .button, element.accessibilityLabel?() == label { return element }
            return (element.accessibilityChildren?() ?? []).lazy.compactMap { find($0 as AnyObject) }.first
        }
        assistiveClient(true)
        defer { assistiveClient(false) }
        settle(window)
        return window.contentView.flatMap { find($0) }
    }

    private func settle(_ window: NSWindow) {
        for _ in 0..<5 {
            window.contentView?.layoutSubtreeIfNeeded()
            RunLoop.main.run(mode: .default, before: Date())
        }
    }

    private func wait(line: UInt = #line, _ condition: () -> Bool) async throws {
        let held = await settles(condition)
        XCTAssertTrue(held, "it never happened", line: line)
    }
}

/// The Tune panel's host with what the tab holds around it.
@MainActor
@Observable
private final class Tune {
    var isOpen = false
    private(set) var closes = 0
    private(set) var saves = 0
    @ObservationIgnored private(set) var made = 0
    @ObservationIgnored let chat: InboxTuningChat
    @ObservationIgnored let loader = InboxTuningPanelLoader()
    @ObservationIgnored private let model: InboxSetupViewModel?
    @ObservationIgnored private let vm: ActionStripViewModel

    init(model: InboxSetupViewModel?, chat: InboxTuningChat, vm: ActionStripViewModel) {
        self.model = model
        self.chat = chat
        self.vm = vm
    }

    var host: InboxTuningPanelHost {
        InboxTuningPanelHost(
            folderID: 1,
            makeChat: { _ in
                self.made += 1
                return self.chat
            },
            vm: vm, onClose: { self.closes += 1 }, setup: model,
            isSetupOpen: Binding(get: { self.isOpen }, set: { self.isOpen = $0 }), onSetupSaved: { self.saves += 1 },
            loader: loader)
    }

    func press(_ button: String) throws {
        try host.inspect().find(button: button).tap()
    }

    func back() throws { try pressIcon("Back") }
    func close() throws { try pressIcon("Close") }

    private func pressIcon(_ label: String) throws {
        try host.inspect().find(viewWithAccessibilityLabel: label).button().tap()
    }
}

private struct TuneBox: View {
    let tune: Tune

    var body: some View { tune.host }
}

/// The presses of "Which reactions are commands?".
@MainActor
@Observable
private final class Box {
    var sheets = 0
}

/// The Inbox tab with the app's setup, as `ActionStripView` wires it.
private struct Tab: View {
    let app: AppState
    let vm: ActionStripViewModel
    var box = Box()
    var chat: InboxTuningChat?
    var tuneOpen = false
    var tuneSetupOpen = false

    var body: some View {
        ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .on(lastCheck: nil), isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in }, makeTuneChat: { _ in chat },
            cheatSheetRequests: box.sheets, setup: app.inboxSetup.model, showsSetup: app.inboxSetup.showsSetup(vm.towerFeed),
            onSetUp: { app.openInboxByItself() }, onShowInbox: { app.selectedDestination = .inbox },
            tuneRequests: app.inboxSetup.tuneRequests, takeTuneRequest: app.inboxSetup.takeTuneRequest,
            tuneOpen: tuneOpen, tuneSetupOpen: tuneSetupOpen)
    }
}
