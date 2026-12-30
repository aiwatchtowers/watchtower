import AppKit
import SwiftUI
import ViewInspector
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest
import GRDB
@testable import WatchtowerDesktop

/// The first setup's screens in the Inbox tab (spec
/// 2026-12-30-inbox-setup-mac): what stands above them, what each offers, and
/// what the tab does around them.
@MainActor
final class InboxSetupViewTests: XCTestCase {
    private typealias Sample = InboxSetupSample

    private static let cleared: Int64 = 1_763_290_000
    private static let changed = "The rules changed meanwhile. Look again."
    private static let suite = "InboxSetupViewTests"
    private var pool: DatabasePool!
    private var path = ""

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
    }

    override func tearDown() {
        UserDefaults.standard.removeObject(forKey: InboxFreshStartClosed.key(dbPath: pool.path))
        UserDefaults().removePersistentDomain(forName: Self.suite)
        pool = nil
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Above the setup

    /// APPROVAL-01: on every screen, above everything else on it.
    func testApprovalsAreAboveTheSetup() async throws {
        for screen in Sample.Screen.allCases {
            let model = try await Sample.on(screen).model
            for (count, line) in [(1, "1 approval waits for you"), (3, "3 approvals wait for you")] {
                var opened = 0
                var sut = InboxSetupView(model: model, place: .first, approvals: count)
                sut.onOpenApprovals = { opened += 1 }
                XCTAssertEqual(try texts(sut).first, line, "\(screen)")
                let plate = try sut.inspect().find(InboxSetupLine.self)
                XCTAssertThrowsError(try plate.find(ViewType.ScrollView.self, relation: .parent), "\(screen): it scrolls away")
                try sut.inspect().find(button: "Open").tap()
                XCTAssertEqual(opened, 1, "\(screen)")
            }
            let none = try texts(InboxSetupView(model: model, place: .first))
            XCTAssertFalse(none.contains { $0.contains("approval") }, "\(screen)")
        }
    }

    func testOpenShowsNeedsApproval() async throws {
        let vm = try await strip(feed("new", approvals: 1))
        var leaves = 0
        var sut = tab(vm, try await Sample.on(.words).model, showsSetup: true)
        sut.onShowInbox = { leaves += 1 }
        XCTAssertNoThrow(try sut.inspect().find(text: "1 approval waits for you"))
        try sut.inspect().find(button: "Open").tap()
        XCTAssertEqual(vm.listFilter, .needsApproval)
        XCTAssertEqual(leaves, 1)
    }

    /// The "?" card's cheat sheet opens in the usual Inbox, not under the setup.
    func testTheCheatSheetLeavesTheSetup() async throws {
        let vm = try await strip(feed("new"))
        var leaves = 0
        var sut = tab(vm, try await Sample.on(.words).model, showsSetup: true)
        sut.onShowInbox = { leaves += 1 }
        let app = AppState.isolated()
        let host = NSHostingView(rootView: sut.environment(app))
        let window = window(host)
        defer { window.close() }
        XCTAssertEqual(leaves, 0)
        sut.cheatSheetRequests += 1
        host.rootView = sut.environment(app)
        try await wait {
            host.layoutSubtreeIfNeeded()
            return leaves == 1
        }
    }

    func testFeedFailureKeepsTheWords() async throws {
        let vm = try await strip(feed("new"))
        let sample = try await Sample.on(.words)
        try XCTUnwrap(vm.feedLoader).showForShots(
            .ready(stale: Date()), failure: TowerFailure(kind: .down, sentence: Sample.down), reconnectingLine: false)
        let shown = try texts(tab(vm, sample.model, showsSetup: true))
        let failure = try XCTUnwrap(shown.firstIndex { $0.contains(Sample.down) })
        let question = try XCTUnwrap(shown.firstIndex(of: InboxSetupView.question))
        XCTAssertLessThan(failure, question)
        XCTAssertEqual(sample.model.words, Sample.words)
        XCTAssertEqual(sample.model.screen, .words)
    }

    // MARK: - Which screen

    func testSetUpElsewhereKeepsTheWords() async throws {
        let app = AppState.isolated()
        let sample = try await Sample.on(.words)
        try await wait { sample.clock.hasSleeper(at: .milliseconds(500)) }
        sample.clock.advance(by: .milliseconds(500))
        try await wait { sample.store.row != .none }
        app.inboxSetup.attach(sample.model)
        app.openInboxByItself()
        let vm = try await strip(feed("new"))
        XCTAssertTrue(app.inboxSetup.showsSetup(vm.towerFeed))

        sample.tower.setup.state = "rules"
        vm.receiveTowerFeed(try feed("rules"))
        XCTAssertFalse(app.inboxSetup.showsSetup(vm.towerFeed), "the usual Inbox")
        await sample.model.load()
        let sut = tab(vm, sample.model, showsSetup: app.inboxSetup.showsSetup(vm.towerFeed))
        XCTAssertThrowsError(try sut.inspect().find(InboxSetupView.self))
        XCTAssertThrowsError(try sut.inspect().find(text: InboxSetupLine.notSetUp))
        XCTAssertEqual(sample.model.words, Sample.words)
        XCTAssertEqual(sample.store.row, .kept(InboxSetupKept(words: Sample.words, important: [], notReally: [])))
    }

    /// The refused list is gone and other rules are in force: the usual Inbox
    /// here would look like a save.
    func testARefusedSaveKeepsTheSetupOnTheScreen() async throws {
        for state in ["new", "rules"] {
            let (app, vm, sample) = try await opened(on: .check)
            sample.changeElsewhere(rules: [Sample.tickets.saved("k1"), Sample.release.saved("k2")])
            let saved = await sample.model.looksRight(in: .first)
            XCTAssertFalse(saved)
            vm.receiveTowerFeed(try feed(state)) // before the feed heard, and after
            let shown = { app.inboxSetup.showsSetup(vm.towerFeed) }
            XCTAssertTrue(shown(), state)
            let sut = tab(vm, sample.model, showsSetup: shown())
            XCTAssertTrue(try texts(sut).contains(Self.changed), state)

            try sut.inspect().find(button: "Remove").tap()
            XCTAssertEqual(sample.model.rules.count, 1)
            XCTAssertTrue(shown(), "Remove")
            sample.model.editWords()
            XCTAssertTrue(shown(), "Edit My Words")
            _ = sample.model.backFromWords()
            sample.tower.saveError = nil
            let after = await sample.model.looksRight(in: .first)
            XCTAssertTrue(after)
            XCTAssertFalse(shown(), "the save worked")
        }
    }

    func testARefusedSkipKeepsTheSetupOnTheScreen() async throws {
        for (rules, screen) in [([Sample.tickets.saved("k1")], InboxSetupViewModel.Screen.check), ([], .words)] {
            let (app, vm, sample) = try await opened(on: .words)
            sample.changeElsewhere(rules: rules)
            let skipped = await sample.model.skip()
            XCTAssertFalse(skipped)
            vm.receiveTowerFeed(try feed(sample.model.state))
            XCTAssertTrue(app.inboxSetup.showsSetup(vm.towerFeed))
            XCTAssertEqual(sample.model.screen, screen)
            XCTAssertTrue(try texts(tab(vm, sample.model, showsSetup: true)).contains(Self.changed))
            sample.tower.saveError = nil
            let after = screen == .check ? await sample.model.looksRight(in: .first) : await sample.model.skip()
            XCTAssertTrue(after)
            XCTAssertFalse(app.inboxSetup.showsSetup(vm.towerFeed))
        }
    }

    func testARefusedSaveIsToldAfterAFailedRead() async throws {
        let (app, vm, sample) = try await opened(on: .check)
        sample.changeElsewhere(rules: [Sample.tickets.saved("k1")])
        sample.tower.getError = TowerWriteError(Sample.down)
        await sample.model.looksRight(in: .first)
        vm.receiveTowerFeed(try feed("rules"))
        XCTAssertEqual(sample.model.screen, .unreadable(Sample.down))
        XCTAssertTrue(app.inboxSetup.showsSetup(vm.towerFeed))
        sample.tower.getError = nil
        try tab(vm, sample.model, showsSetup: true).inspect().find(button: "Try Again").tap()
        try await wait { sample.model.screen == .check }
        XCTAssertTrue(app.inboxSetup.showsSetup(vm.towerFeed))
        XCTAssertTrue(try texts(tab(vm, sample.model, showsSetup: true)).contains(Self.changed))
    }

    /// Leaving the tab ends a refusal that was seen; one that came while the
    /// owner was away waits for them.
    func testLeavingTheTabEndsOnlyARefusalThatWasSeen() async throws {
        let (app, vm, sample) = try await opened(on: .check)
        sample.changeElsewhere(rules: [Sample.tickets.saved("k1")])
        await sample.model.looksRight(in: .first)
        app.pickedDestination = .inbox
        XCTAssertTrue(app.inboxSetup.showsSetup(vm.towerFeed), "Inbox pressed again is not leaving")
        app.selectedDestination = .targets
        XCTAssertFalse(app.inboxSetup.showsSetup(vm.towerFeed))
        app.pickedDestination = .inbox
        XCTAssertFalse(app.inboxSetup.showsSetup(vm.towerFeed), "the usual Inbox")

        let (away, strip, late) = try await opened(on: .check)
        late.changeElsewhere(rules: [Sample.tickets.saved("k1")])
        away.selectedDestination = .targets
        await late.model.looksRight(in: .first)
        strip.receiveTowerFeed(try feed("rules"))
        away.selectedDestination = .inbox
        XCTAssertFalse(away.inboxSetup.showsSetup(strip.towerFeed), "opened on something: the usual Inbox")
        away.pickedDestination = .inbox
        XCTAssertTrue(away.inboxSetup.showsSetup(strip.towerFeed))
        XCTAssertTrue(try texts(tab(strip, late.model, showsSetup: true)).contains(Self.changed))
    }

    /// Tune says it itself: the tab stays the usual Inbox around it.
    func testARefusedSaveInTuneStaysInTune() async throws {
        let app = AppState.isolated()
        let sample = Sample(state: "rules", rules: [Sample.colleague.saved("k1")])
        app.inboxSetup.attach(sample.model)
        app.openInboxByItself()
        let vm = try await strip(feed("rules"))
        await sample.model.openEdit()
        sample.changeElsewhere(rules: [Sample.tickets.saved("k2")])
        let gate = HeldGate()
        sample.tower.getGate = gate
        let tune = InboxSetupView(model: sample.model, place: .tune)
        try tune.inspect().find(button: "Looks Right").tap()
        try await wait { gate.isHolding }
        XCTAssertFalse(app.inboxSetup.showsSetup(vm.towerFeed), "while it is read again")
        gate.release()
        try await wait { sample.model.changedLine != nil }
        XCTAssertFalse(app.inboxSetup.showsSetup(vm.towerFeed))
        let shown = try texts(tune)
        XCTAssertTrue(shown.contains(Self.changed))
        XCTAssertTrue(shown.contains(Sample.tickets.label), "the current list")
    }

    func testLeavingDuringTheReadAfterARefusalKeepsTheNews() async throws {
        let (app, vm, sample) = try await opened(on: .check)
        sample.changeElsewhere(rules: [Sample.tickets.saved("k1")])
        let gate = HeldGate()
        sample.tower.getGate = gate
        let press = Task { await sample.model.looksRight(in: .first) }
        try await wait { gate.isHolding }
        app.selectedDestination = .targets
        gate.release()
        let saved = await press.value
        XCTAssertFalse(saved)
        vm.receiveTowerFeed(try feed("rules"))
        app.pickedDestination = .inbox
        XCTAssertTrue(app.inboxSetup.showsSetup(vm.towerFeed))
        XCTAssertTrue(try texts(tab(vm, sample.model, showsSetup: true)).contains(Self.changed))
    }

    /// Skipping would leave the rules made elsewhere in force.
    func testNoSkipOnceTheInboxIsSetUp() async throws {
        let sample = try await Sample.on(.checkChanged)
        sample.model.editWords()
        let shown = try texts(InboxSetupView(model: sample.model, place: .first))
        XCTAssertTrue(shown.contains("Set Up Inbox"))
        XCTAssertFalse(shown.contains("Just show what waits for me"))
    }

    /// Only a line that is on the screen counts as told.
    func testALineIsToldOnceItIsOnTheScreen() async throws {
        for screen in [Sample.Screen.checkChanged, .checkSaveFailed, .wordsChanged, .skipFailed] {
            let model = try await Sample.on(screen).model
            XCTAssertTrue(model.hasNews, "\(screen)")
            let window = host(InboxSetupView(model: model, place: .first))
            defer { window.close() }
            try await wait {
                window.contentView?.layoutSubtreeIfNeeded()
                return !model.hasNews
            }
        }
        let sample = try await Sample.on(.check)
        sample.changeElsewhere(rules: [Sample.tickets.saved("k1")])
        sample.tower.getError = TowerWriteError(Sample.down)
        await sample.model.looksRight(in: .first)
        let window = host(InboxSetupView(model: sample.model, place: .first))
        defer { window.close() }
        for _ in 0..<500 { await Task.yield() }
        window.contentView?.layoutSubtreeIfNeeded()
        XCTAssertTrue(sample.model.hasNews, "the screen says only that the setup can't be read")
        sample.tower.getError = nil
        await sample.model.load()
        try await wait {
            window.contentView?.layoutSubtreeIfNeeded()
            return !sample.model.hasNews
        }
    }

    func testNotSetUpLineOnlyWhileNew() async throws {
        for (state, isShown) in [("new", true), ("rules", false), ("skipped", false)] {
            var presses = 0
            var sut = tab(try await strip(feed(state)), try await Sample.on(.words).model)
            sut.onSetUp = { presses += 1 }
            XCTAssertEqual(try texts(sut).contains(InboxSetupLine.notSetUp), isShown, state)
            guard isShown else { continue }
            try sut.inspect().find(button: "Set Up").tap()
            XCTAssertEqual(presses, 1)
        }
        // Saved a moment ago: the feed has not heard yet.
        let saved = Sample(state: "rules")
        await saved.model.load()
        let sut = tab(try await strip(feed("new")), saved.model)
        XCTAssertThrowsError(try sut.inspect().find(text: InboxSetupLine.notSetUp))
    }

    func testDefaultsDrawTodaysInbox() async throws {
        let vm = try await strip(feed("new", freshStart: "done"))
        let sut = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .on(lastCheck: nil), isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in })
        XCTAssertThrowsError(try sut.inspect().find(InboxSetupView.self))
        XCTAssertThrowsError(try sut.inspect().find(InboxSetupLine.self))
        XCTAssertThrowsError(try sut.inspect().find(InboxFreshStartLine.self))
        XCTAssertNoThrow(try sut.inspect().find(viewWithAccessibilityIdentifier: InboxCardPane<EmptyView>.identifier))
    }

    // MARK: - The clearing

    func testClearingLineClosesPerDatabase() async throws {
        let model = try await Sample.on(.words).model
        let vm = try await strip(feed("rules", freshStart: "done"))
        try tab(vm, model).inspect().find(InboxFreshStartLine.self).find(ViewType.Button.self).tap()
        XCTAssertEqual(InboxFreshStartClosed.at(dbPath: pool.path), Self.cleared)
        XCTAssertThrowsError(try tab(vm, model).inspect().find(InboxFreshStartLine.self))

        let later = try await strip(feed("rules", freshStart: "done", at: Self.cleared + 1))
        XCTAssertNoThrow(try tab(later, model).inspect().find(InboxFreshStartLine.self), "a later clearing")

        let (other, otherPath) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: otherPath) }
        let elsewhere = try await strip(feed("rules", freshStart: "done"), pool: other)
        XCTAssertNoThrow(try tab(elsewhere, model).inspect().find(InboxFreshStartLine.self), "another database")
    }

    func testPendingClearingHasNoCloseButton() async throws {
        let model = try await Sample.on(.words).model
        let vm = try await strip(feed("rules", freshStart: "pending", error: "the disk is full"))
        let line = try tab(vm, model).inspect().find(InboxFreshStartLine.self)
        XCTAssertNoThrow(try line.find(text: "It did not work last time: the disk is full. It tries again when Watchtower starts."))
        XCTAssertThrowsError(try line.find(ViewType.Button.self))

        // Above the question it has none either, done or not.
        for state in ["pending", "done"] {
            let vm = try await strip(feed("new", freshStart: state))
            let line = try tab(vm, model, showsSetup: true).inspect().find(InboxFreshStartLine.self)
            XCTAssertThrowsError(try line.find(ViewType.Button.self), state)
        }
    }

    func testLooksRightClosesTheDoneClearing() async throws {
        for (screen, button, state) in [(Sample.Screen.check, "Looks Right", "rules"),
                                        (.words, "Just show what waits for me", "skipped")] {
            UserDefaults.standard.removeObject(forKey: InboxFreshStartClosed.key(dbPath: pool.path))
            let sample = try await Sample.on(screen)
            let vm = try await strip(feed("new", freshStart: "done"))
            let asked = try XCTUnwrap(vm.feedLoader).requested
            try tab(vm, sample.model, showsSetup: true).inspect().find(button: button).tap()
            try await wait { InboxFreshStartClosed.at(dbPath: self.pool.path) == Self.cleared }
            XCTAssertEqual(sample.tower.saves.map(\.state), [state])
            XCTAssertEqual(vm.feedLoader?.requested, asked + 1, "the feed is read again")
        }
    }

    /// The usual Inbox is there at once: the line must not flash on it while
    /// the setup is read again.
    func testTheClearingClosesBeforeTheReadAfterTheSave() async throws {
        for (screen, button) in [(Sample.Screen.check, "Looks Right"), (.words, "Just show what waits for me")] {
            UserDefaults.standard.removeObject(forKey: InboxFreshStartClosed.key(dbPath: pool.path))
            let sample = try await Sample.on(screen)
            let gate = HeldGate()
            defer { gate.release() }
            sample.tower.getGate = gate
            let vm = try await strip(feed("new", freshStart: "done"))
            try tab(vm, sample.model, showsSetup: true).inspect().find(button: button).tap()
            try await wait { gate.isHolding }
            XCTAssertTrue(sample.model.isDone)
            XCTAssertEqual(InboxFreshStartClosed.at(dbPath: pool.path), Self.cleared, button)
        }
    }

    func testAFailedSaveClosesNothing() async throws {
        let sample = try await Sample.on(.check)
        sample.tower.saveError = TowerWriteError(Sample.down)
        let vm = try await strip(feed("new", freshStart: "done"))
        try tab(vm, sample.model, showsSetup: true).inspect().find(button: "Looks Right").tap()
        try await wait { sample.model.saveError != nil }
        XCTAssertEqual(InboxFreshStartClosed.at(dbPath: pool.path), 0)
    }

    // MARK: - The screens

    /// What each screen says and offers, besides its title.
    func testEachScreenOffersItsOwnButtons() async throws {
        let first = ["Set Up Inbox", "Just show what waits for me"]
        let check = ["Looks Right", "Edit My Words"]
        let expected: [(Sample.Screen, line: String?, buttons: [String])] = [
            (.empty, nil, first), (.words, nil, first),
            (.long, "Your words are too long: 4,000 characters at most", first),
            (.drafting, "Making your rules…", ["Cancel"]),
            (.failed, "No answer from the AI in 90 seconds. Your words are kept, and nothing is saved yet.",
             ["Try Again", "Save My Guesses", "Just show what waits for me"]),
            (.check, InboxSetupSample.wish, check),
            (.checkEmpty, "No rules. The Inbox shows everything as it is.", check),
            (.checkMany, "Up to 20 rules. Remove 2 to go on", check),
            (.checkUnreadable, "This rule can't be read and does nothing", check),
            (.checkChanged, "The rules changed meanwhile. Look again.", check),
            (.checkWordsChanged, "Your words changed after this list was made. Edit My Words and Set Up Inbox to use them.", check),
            (.checkSaveFailed, Sample.down, ["Try Again", "Edit My Words"]),
            (.skipFailed, "Couldn't save: \(Sample.down)", first),
            (.wordsChanged, "The rules changed meanwhile. Look again.", ["Set Up Inbox"]),
            (.unreadable, "Watchtower sent an answer this app can't read.", ["Try Again"]),
            (.damaged, "Your unsaved words are damaged and can't be shown.", ["Start Over"]),
            (.unsaved, "Not saved yet: \(Sample.down)", first)
        ]
        for (screen, line, buttons) in expected {
            let sut = InboxSetupView(model: try await Sample.on(screen).model, place: .first)
            let shown = try texts(sut)
            if let line { XCTAssertTrue(shown.contains(line), "\(screen): \(shown)") }
            let all = ["Set Up Inbox", "Try Again", "Save My Guesses", "Just show what waits for me", "Cancel", "Looks Right",
                       "Edit My Words", "Start Over"]
            XCTAssertEqual(all.filter(shown.contains), all.filter(buttons.contains), "\(screen)")
            XCTAssertEqual(shown.contains("From your last 14 days. Is this important?"),
                           [.words, .drafting].contains(try model(screen: screen, shown)), "\(screen)")
        }
        let tune = InboxSetupView(model: try await Sample.on(.words).model, place: .tune)
        XCTAssertFalse(try texts(tune).contains("Just show what waits for me"))
    }

    func testRemoveNamesItsRule() async throws {
        let sut = InboxSetupView(model: try await Sample.on(.check).model, place: .first)
        XCTAssertEqual(try sut.inspect().find(button: "Remove").accessibilityLabel().string(),
                       "Remove, Messages to you from Colleague A")
    }

    func testWhatIsOffWhenItCannotGoOn() async throws {
        for (screen, button, isOff) in [(Sample.Screen.words, "Set Up Inbox", false), (.empty, "Set Up Inbox", true), (.long, "Set Up Inbox", true),
                                        (.check, "Looks Right", false), (.checkMany, "Looks Right", true),
                                        (.checkWordsChanged, "Looks Right", false), (.checkEmpty, "Looks Right", false)] {
            let sut = InboxSetupView(model: try await Sample.on(screen).model, place: .first)
            XCTAssertEqual(try sut.inspect().find(button: button).isDisabled(), isOff, "\(screen)")
        }
    }

    func testAGuessIsMarkedAndDropped() async throws {
        let sample = try await Sample.on(.words)
        let sut = InboxSetupView(model: sample.model, place: .first)
        XCTAssertEqual(try sut.inspect().findAll(InboxGuessRow.self).count, 3)
        let shown = try texts(sut)
        for text in ["Colleague B", "You answered them 14 times", "#release", "You were mentioned 9 times", "Project DEMO",
                     "6 open tickets are assigned to you"] {
            XCTAssertTrue(shown.contains(text), text)
        }
        try sut.inspect().find(button: "Important").tap()
        XCTAssertEqual(sample.model.mark(of: Sample.guesses[0]), true)
        try sut.inspect().find(button: "Important ✓").tap()
        XCTAssertNil(sample.model.mark(of: Sample.guesses[0]))
        try sut.inspect().find(button: "Not really").tap()
        XCTAssertEqual(sample.model.mark(of: Sample.guesses[0]), false)
        XCTAssertFalse(try texts(sut).contains("Colleague B"), "it is dropped from this setup")
    }

    /// Go's own refusals already begin with it.
    func testASkipSaysOnceThatItCouldNotSave() async throws {
        let sample = try await Sample.on(.words)
        let refusal = "Couldn't save the Inbox setup: the owner changes it in Watchtower Desktop."
        sample.tower.saveError = TowerWriteError(refusal)
        await sample.model.skip()
        XCTAssertEqual(sample.model.saveError, refusal)
    }

    func testTheCheckScreenSaysThatTheWordsAreNotSaved() async throws {
        let sample = try await Sample.on(.unsaved)
        sample.draft.answer = .success(.init(rules: [Sample.colleague], wishes: []))
        sample.model.setUp()
        try await wait { sample.model.screen == .check }
        let shown = try texts(InboxSetupView(model: sample.model, place: .first))
        let line = try XCTUnwrap(shown.firstIndex(of: "Not saved yet: \(Sample.down)"))
        XCTAssertLessThan(line, try XCTUnwrap(shown.firstIndex(of: "Looks Right")))
    }

    func testDraftFailureIsOneSentence() {
        let tail = " Your words are kept, and nothing is saved yet."
        XCTAssertEqual(InboxSetupView.draftFailure("No answer from the AI in 90 seconds"), "No answer from the AI in 90 seconds." + tail)
        XCTAssertEqual(InboxSetupView.draftFailure("the AI is not connected."), "The AI is not connected." + tail)
        XCTAssertEqual(InboxSetupView.draftFailure("Connected?"), "Connected?" + tail)
    }

    // MARK: - On screen

    /// The tab reads the setup as it opens, and again when the feed says it changed.
    func testTheTabReadsTheSetup() async throws {
        let sample = Sample()
        let vm = try await strip(feed("new"))
        let window = host(tab(vm, sample.model, showsSetup: true).environment(AppState.isolated()))
        defer { window.close() }
        try await wait { sample.model.screen == .words }
        XCTAssertEqual(sample.tower.reads, 1)
        sample.tower.setup.waiting = 4
        vm.receiveTowerFeed(try feed("new", waiting: 4))
        window.contentView?.layoutSubtreeIfNeeded()
        try await wait { sample.model.waiting == 4 }
        XCTAssertEqual(sample.tower.reads, 2)
    }

    /// The quit writes the last words once: what came after would be lost.
    func testTheFieldTakesNothingOnceTheAppEnds() async throws {
        let model = try await Sample.on(.words).model
        let window = host(InboxSetupView(model: model, place: .first))
        defer { window.close() }
        let field = try XCTUnwrap(window.contentView.flatMap(textView))
        XCTAssertTrue(field.isEditable)
        await model.finishForQuit()
        try await wait {
            window.contentView?.layoutSubtreeIfNeeded()
            return !field.isEditable
        }
    }

    // MARK: - Helpers

    /// Of the screens above, the ones that show the guesses: the words'.
    private func model(screen: Sample.Screen, _ shown: [String]) throws -> InboxSetupViewModel.Screen {
        guard shown.contains(InboxSetupView.question), ![.unreadable, .damaged].contains(screen) else { return .check }
        return .words
    }

    private func texts(_ view: some View) throws -> [String] {
        try view.inspect().findAll(ViewType.Text.self).map { try $0.string() }
    }

    private func feed(
        _ state: String,
        approvals: Int = 0,
        freshStart: String = "none",
        at: Int64 = InboxSetupViewTests.cleared,
        error: String = "",
        waiting: Int = 0
    ) throws -> Feed {
        let needsApproval = InboxListFeeds.folder(2, kind: .approvals, title: "Needs approval", waiting: approvals)
        var feed = InboxListFeeds.feed(folders: [InboxListFeeds.root, needsApproval], cards: [])
        feed.setup = FeedSetup(state: state, freshStart: freshStart, freshStartAt: at, freshStartError: error, waiting: waiting)
        return feed
    }

    private func strip(_ feed: Feed, pool: DatabasePool? = nil) async throws -> ActionStripViewModel {
        let pool: DatabasePool = pool ?? self.pool
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(),
                                      defaults: try XCTUnwrap(UserDefaults(suiteName: Self.suite)))
        await vm.follow(try FeedCaseTransport.serving(feed, pool: pool))
        XCTAssertNotNil(vm.towerFeed)
        return vm
    }

    /// The Inbox opened by itself, its setup on `screen`.
    private func opened(on screen: Sample.Screen) async throws -> (AppState, ActionStripViewModel, Sample) {
        let app = AppState.isolated()
        let sample = try await Sample.on(screen)
        app.inboxSetup.attach(sample.model)
        app.openInboxByItself()
        let vm = try await strip(feed("new"))
        XCTAssertTrue(app.inboxSetup.showsSetup(vm.towerFeed))
        return (app, vm, sample)
    }

    private func tab(_ vm: ActionStripViewModel, _ setup: InboxSetupViewModel, showsSetup: Bool = false) -> ActionStripActionsView {
        var tab = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .on(lastCheck: nil), isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in })
        tab.setup = setup
        tab.showsSetup = showsSetup
        return tab
    }

    /// In a window that is never put on screen.
    private func host(_ view: some View) -> NSWindow {
        window(NSHostingView(rootView: view))
    }

    private func window(_ host: NSView) -> NSWindow {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 900, height: 600), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = host
        host.layoutSubtreeIfNeeded()
        return window
    }

    private func textView(_ view: NSView) -> NSTextView? {
        view as? NSTextView ?? view.subviews.lazy.compactMap(textView).first
    }

    private func wait(line: UInt = #line, _ condition: () -> Bool) async throws {
        let held = await settles(condition)
        XCTAssertTrue(held, "it never happened", line: line)
    }
}
