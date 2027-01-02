import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The Inbox setup's model over fakes, put in each state its screens draw:
/// the shots' and the view tests' one source. Sample data only.
@MainActor
struct InboxSetupSample {
    static let words = "Anything from Colleague A. The release channel, but only when something breaks. Tickets assigned to me."
    static let down = "Watchtower's background service isn't running"
    static let wish = "“Only when something breaks” can't be a rule yet. You can ask for it later in Tune."

    static let colleague = rule("Messages to you from Colleague A", senders: ["1:U1"])
    static let tickets = rule("Tickets assigned to you", projects: ["jira:DEMO"])
    static let release = rule("Thread replies and reactions in #release", action: "fold", channels: ["1:C1"])

    static let guesses = [
        InboxGuess(kind: "person", id: "1:U2", name: "Colleague B", count: 14,
                   rule: rule("Messages to you from Colleague B", origin: "guess", senders: ["1:U2"])),
        InboxGuess(kind: "channel", id: "1:C1", name: "release", count: 9,
                   rule: rule("Messages to you in #release", origin: "guess", channels: ["1:C1"])),
        InboxGuess(kind: "project", id: "jira:DEMO", name: "DEMO", count: 6,
                   rule: rule("Tickets assigned to you in DEMO", origin: "guess", projects: ["jira:DEMO"]))
    ]

    let tower: Tower
    let draft = Draft()
    let store = Store()
    let clock = TowerTestClock()
    let model: InboxSetupViewModel

    init(state: String = "new", rules: [InboxRule] = []) {
        tower = Tower(InboxSetupGetResponse(
            state: state, words: "", revision: 1, freshStart: "none", freshStartAt: 0, waiting: 0, hasData: true,
            rules: rules, guesses: Self.guesses))
        model = InboxSetupViewModel(tower: tower, draft: draft, store: store, clock: clock)
    }

    static func rule(
        _ label: String,
        key: String = "",
        action: String = "top",
        origin: String = "words",
        senders: [String] = [],
        channels: [String] = [],
        projects: [String] = [],
        unreadable: Bool = false
    ) -> InboxRule {
        InboxRule(key: key, action: action, label: label, origin: origin, senders: senders, channels: channels,
                  projects: projects, kinds: [], unreadable: unreadable)
    }

    enum Screen: CaseIterable {
        case loading, empty, words, long, drafting, failed, check, checkEmpty, checkMany, checkUnreadable, checkChanged
        case checkWordsChanged, checkSaveFailed, skipFailed, wordsChanged, unreadable, damaged, unsaved
    }

    /// The model with `screen` on it, reached as the owner reaches it.
    static func on(_ screen: Screen) async throws -> Self {
        let sample: Self
        switch screen {
        case .checkUnreadable:
            sample = Self(state: "rules", rules: [
                tickets.saved("k1"),
                rule("Reactions in #release", key: "k2", action: "fold", unreadable: true)
            ])
        default:
            sample = Self()
        }
        try await sample.reach(screen)
        return sample
    }

    private func reach(_ screen: Screen) async throws {
        guard screen != .loading else { return }
        prepare(screen)
        await model.load()
        guard ![.empty, .unreadable, .damaged, .checkUnreadable].contains(screen) else { return }
        model.words = screen == .long
            ? String(repeating: "The release channel, but only when something breaks. ", count: 80) : Self.words
        switch screen {
        case .words, .long: return
        case .skipFailed:
            tower.saveError = TowerWriteError(Self.down)
            await model.skip()
        case .unsaved: try await failToKeep()
        default: try await setUp(screen)
        }
    }

    /// What the tower, the AI and the store answer on the way to `screen`.
    private func prepare(_ screen: Screen) {
        draft.hangs = screen == .drafting
        draft.answer = .success(.init(rules: [Self.colleague], wishes: []))
        switch screen {
        case .unreadable: tower.getError = TowerWriteError(TowerText.unreadableAnswer)
        case .damaged: store.row = .damaged
        case .failed: draft.answer = .failure(.noAnswer)
        case .check:
            draft.answer = .success(.init(rules: [Self.colleague, Self.tickets, Self.release], wishes: [Self.wish]))
        case .checkMany:
            let rules = (1...22).map { number in
                Self.rule("Messages to you from Colleague \(number)", action: number.isMultiple(of: 4) ? "fold" : "top",
                          senders: ["1:U\(number)"])
            }
            draft.answer = .success(.init(rules: rules, wishes: []))
        default: break
        }
    }

    private func failToKeep() async throws {
        store.writeError = TowerWriteError(Self.down)
        try await settled { clock.hasSleeper(at: .milliseconds(500)) }
        clock.advance(by: .milliseconds(500))
        try await settled { model.unsavedLine != nil }
    }

    /// Set Up Inbox pressed, and what the owner did with the list.
    private func setUp(_ screen: Screen) async throws {
        if [.drafting, .failed].contains(screen) { model.setMark(true, for: Self.guesses[0]) }
        model.setUp()
        try await settled { (model.screen == .drafting) == (screen == .drafting) }
        switch screen {
        case .checkEmpty: model.remove(Self.colleague)
        case .checkSaveFailed:
            tower.saveError = TowerWriteError(Self.down)
            await model.looksRight(in: .first)
        case .checkWordsChanged: model.receive(words: "less of #release")
        case .checkChanged, .wordsChanged:
            changeElsewhere(rules: screen == .checkChanged ? [Self.tickets.saved("k1")] : [])
            await model.looksRight(in: .first)
        default: break
        }
    }

    /// Set up in another window since: the next save is refused.
    func changeElsewhere(rules: [InboxRule]) {
        tower.setup.state = rules.isEmpty ? "skipped" : "rules"
        tower.setup.rules = rules
        tower.setup.revision += 1
        tower.saveError = TowerWriteError("The rules changed meanwhile. Look again.", code: .changed)
    }

    private struct NeverSettled: Error {}

    private func settled(_ condition: () -> Bool) async throws {
        guard await settles(condition) else { throw NeverSettled() }
    }

    @MainActor
    final class Tower: InboxSetupTower {
        var setup: InboxSetupGetResponse
        var getError: TowerWriteError?
        var saveError: TowerWriteError?
        /// Holds the next read's answer.
        var getGate: HeldGate?
        private(set) var reads = 0
        private(set) var saves: [(state: String, words: String)] = []

        init(_ setup: InboxSetupGetResponse) {
            self.setup = setup
        }

        func get() async throws -> InboxSetupGetResponse {
            reads += 1
            await getGate?.pass()
            if let getError { throw getError }
            return setup
        }

        func save(state: String, words: String, revision: Int64, rules: [InboxRule]) async throws {
            if let saveError { throw saveError }
            saves.append((state, words))
            setup.state = state
            setup.words = words
            setup.revision += 1
            if state == "rules" { setup.rules = rules }
        }
    }

    @MainActor
    final class Draft: InboxSetupDrafting {
        var answer: Result<InboxSetupDraft, InboxSetupDraftError> = .success(.init(rules: [], wishes: []))
        var hangs = false
        private(set) var words: [String] = []

        func draft(words: String, important: [InboxSetupMark]) async throws -> InboxSetupDraft {
            self.words.append(words)
            // Until the model ends the call, at the latest as it goes.
            if hangs { try await Task.sleep(for: .seconds(3_600)) }
            return try answer.get()
        }
    }

    @MainActor
    final class Store: InboxSetupWordsStore {
        var row = InboxSetupKeptRead.none
        var writeError: TowerWriteError?

        func read() async throws -> InboxSetupKeptRead { row }

        func write(_ kept: InboxSetupKept?) async throws {
            if let writeError { throw writeError }
            row = kept.map(InboxSetupKeptRead.kept) ?? .none
        }
    }
}

extension InboxRule {
    func saved(_ key: String) -> Self {
        var rule = self
        rule.key = key
        return rule
    }
}

/// The Inbox's first setup in its tab, against
/// `docs/design/mockups/inbox-setup-mac` (A–L) and `quiet-start` (1, 2, 8, 9, 13).
@MainActor
enum InboxSetupShotFixtures {
    private static var paths: [String] = []
    private static let defaultsSuite = "InboxSetupShotFixtures"

    static func cleanUp() {
        paths.forEach(TestDatabase.cleanup(path:))
        paths = []
        UserDefaults().removePersistentDomain(forName: defaultsSuite)
    }

    static var shots: [DesignShot] {
        let screens: [(String, InboxSetupSample.Screen)] = [
            ("empty", .empty), ("words", .words), ("words-long", .long), ("drafting", .drafting), ("failed", .failed), ("check", .check),
            ("check-empty", .checkEmpty), ("check-many", .checkMany), ("check-unreadable", .checkUnreadable),
            ("check-changed", .checkChanged), ("check-words-changed", .checkWordsChanged),
            ("check-save-failed", .checkSaveFailed), ("skip-failed", .skipFailed), ("words-changed", .wordsChanged),
            ("unreadable", .unreadable), ("damaged", .damaged), ("unsaved", .unsaved)
        ]
        return screens.map { name, screen in shot(name) { try await tab(screen) } } + [
            shot("approvals") { try await tab(.words, approvals: 1) },
            shot("approvals-long") { try await tab(.long, approvals: 3, freshStart: "pending", error: "the disk is full") },
            shot("clearing") { try await tab(.words, freshStart: "pending", error: "the disk is full") },
            shot("clearing-done") { try await tab(.words, freshStart: "done") },
            shot("from-home") { try await tab(.words, showsSetup: false) },
            shot("list-clearing") { try await tab(.words, state: "rules", freshStart: "done", showsSetup: false) }
        ]
    }

    private static func shot(_ name: String, _ prepare: @escaping @MainActor () async throws -> AnyView) -> DesignShot {
        DesignShot(name: "inbox-setup-\(name)", prepare: prepare, size: NSSize(width: 1010, height: 620))
    }

    private static func tab(
        _ screen: InboxSetupSample.Screen,
        state: String = "new",
        approvals: Int = 0,
        freshStart: String = "none",
        error: String = "",
        showsSetup: Bool = true
    ) async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let defaults = UserDefaults(suiteName: defaultsSuite) ?? .standard
        defaults.removePersistentDomain(forName: defaultsSuite)
        var feed = try InboxListShotFixtures.feed()
        if let index = feed.folders.firstIndex(where: { $0.kind == .approvals }) { feed.folders[index].waiting = approvals }
        feed.setup = FeedSetup(state: state, freshStart: freshStart, freshStartAt: freshStart == "done" ? 1_763_290_000 : 0,
                               freshStartError: error, waiting: 0)
        // Labeled: the init's last closure is findCLI, not the clock.
        // swiftlint:disable:next trailing_closure
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: defaults, clock: { InboxListFeeds.now })
        await vm.followWriting(try FeedCaseTransport.serving(feed, pool: pool))
        await vm.selectListEntry("o101", byOwner: false)
        var inbox = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .on(lastCheck: nil), isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in })
        inbox.now = InboxListFeeds.now
        inbox.setup = try await InboxSetupSample.on(screen).model
        inbox.showsSetup = showsSetup
        return AnyView(inbox.environment(AppState()).detailBackground())
    }
}
