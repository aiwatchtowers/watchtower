import XCTest
import GRDB
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

final class InboxLearnedRulesViewModelTests: XCTestCase {
    private var pool: DatabasePool!
    private var dbPath: String!

    override func setUp() {
        super.setUp()
        do {
            dbPath = NSTemporaryDirectory() + "learned_rules_vm_\(UUID().uuidString).db"
            pool = try DatabasePool(path: dbPath)
            try pool.write { db in
                try db.execute(sql: TestDatabase.schema)
            }
        } catch {
            XCTFail("setUp failed: \(error)")
        }
    }

    override func tearDown() {
        pool = nil
        TestDatabase.cleanup(path: dbPath)
        super.tearDown()
    }

    // MARK: - testListsSeparatesMutesAndBoosts

    @MainActor
    func testListsSeparatesMutesAndBoosts() async throws {
        try await pool.write { db in
            try TestDatabase.insertLearnedRule(db, scopeKey: "sender:U1", weight: -0.5, source: "implicit", ruleType: "source_mute")
            try TestDatabase.insertLearnedRule(db, scopeKey: "sender:U2", weight: 0.8, source: "explicit_feedback", ruleType: "source_boost")
            try TestDatabase.insertLearnedRule(db, scopeKey: "channel:C1", weight: -0.7, source: "user_rule", ruleType: "source_mute")
        }

        let vm = InboxLearnedRulesViewModel(db: pool)
        await vm.load()

        XCTAssertEqual(vm.mutes.count, 2, "Expected 2 mutes (weight < 0)")
        XCTAssertTrue(vm.mutes.allSatisfy { $0.weight < 0 }, "All mutes should have negative weight")
        XCTAssertEqual(vm.boosts.count, 1, "Expected 1 boost (weight > 0)")
        XCTAssertTrue(vm.boosts.allSatisfy { $0.weight > 0 }, "All boosts should have positive weight")
    }

    /// Board #670: a rule that cannot be stored is not swallowed: the add
    /// answers false (the sheet stays open) and says why for the sheet.
    @MainActor
    func testAFailedAddSaysWhyForTheSheet() async throws {
        try await pool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER fail_rule BEFORE INSERT ON inbox_learned_rules
                BEGIN SELECT RAISE(ABORT, 'disk full'); END
                """)
        }
        let vm = InboxLearnedRulesViewModel(db: pool)
        let stored = await vm.addRule(ruleType: "source_mute", scopeKey: "sender:U9", weight: -0.5)
        XCTAssertFalse(stored)
        XCTAssertNotNil(vm.addError)
        XCTAssertNil(vm.errorMessage, "the list's own banner stays for removals")
        XCTAssertTrue(vm.mutes.isEmpty)
    }

    // MARK: - testAddManualRule

    @MainActor
    func test_INBOX_05_add_manual_rule() async throws {
        // BEHAVIOR INBOX-05 — see docs/inventory/inbox-pulse.md
        // Learned tab adds a manual rule that surfaces immediately.
        // Do not weaken or remove without explicit owner approval.
        let vm = InboxLearnedRulesViewModel(db: pool)
        await vm.addRule(ruleType: "source_mute", scopeKey: "sender:U9", weight: -0.5)

        // Verify DB row has source='user_rule'
        let rows = try await pool.read { db -> [Row] in
            try Row.fetchAll(db, sql: "SELECT * FROM inbox_learned_rules WHERE scope_key = 'sender:U9'")
        }
        XCTAssertEqual(rows.count, 1)
        let sourceValue: String = rows[0]["source"]
        XCTAssertEqual(sourceValue, "user_rule")
        let weightValue: Double = rows[0]["weight"]
        XCTAssertEqual(weightValue, -0.5)

        // ViewModel should reflect the new mute
        XCTAssertEqual(vm.mutes.count, 1)
        XCTAssertEqual(vm.mutes[0].scopeKey, "sender:U9")
    }

    // MARK: - testRemoveRule

    @MainActor
    func test_INBOX_05_remove_rule() async throws {
        // BEHAVIOR INBOX-05 — see docs/inventory/inbox-pulse.md
        // Learned tab removes a rule, persisted to DB.
        // Do not weaken or remove without explicit owner approval.
        try await pool.write { db in
            try TestDatabase.insertLearnedRule(db, scopeKey: "sender:U1", weight: -0.5, source: "implicit", ruleType: "source_mute")
        }

        let vm = InboxLearnedRulesViewModel(db: pool)
        await vm.load()
        XCTAssertEqual(vm.mutes.count, 1)

        let rule = vm.mutes[0]
        await vm.remove(rule)

        // Row should be deleted
        let count = try await pool.read { db -> Int in
            try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM inbox_learned_rules") ?? 0
        }
        XCTAssertEqual(count, 0)
        XCTAssertTrue(vm.mutes.isEmpty)
    }

    // MARK: - testEmptyInitialState

    @MainActor
    func testEmptyInitialState() async {
        let vm = InboxLearnedRulesViewModel(db: pool)
        XCTAssertTrue(vm.mutes.isEmpty)
        XCTAssertTrue(vm.boosts.isEmpty)
    }

    // MARK: - testLoadReflectsUpdatedDB

    @MainActor
    func testLoadReflectsUpdatedDB() async throws {
        let vm = InboxLearnedRulesViewModel(db: pool)
        await vm.load()
        XCTAssertTrue(vm.mutes.isEmpty)

        try await pool.write { db in
            try TestDatabase.insertLearnedRule(db, scopeKey: "channel:C99", weight: -0.3, source: "implicit", ruleType: "source_mute")
        }

        await vm.load()
        XCTAssertEqual(vm.mutes.count, 1)
        XCTAssertEqual(vm.mutes[0].scopeKey, "channel:C99")
    }
}

/// The rules of the Inbox setup in Learned Rules (spec
/// 2026-12-30-inbox-setup-mac, J, and quiet start, screen 11).
@MainActor
extension InboxLearnedRulesViewModelTests {
    private typealias Sample = InboxSetupSample

    private static let words = "Anything from Colleague A"
    private static let changed = "The rules changed meanwhile. Look again."
    private static let colleague = Sample.colleague.saved("k1")
    private static let tickets = Sample.tickets.saved("k2")
    private static let broken = Sample.rule("Reactions in #release", key: "k3", action: "fold", unreadable: true)

    private func opened(_ tower: RulesTower, onChange: @escaping () async -> Void = {}) async -> InboxLearnedRulesViewModel {
        let vm = InboxLearnedRulesViewModel(db: pool, tower: tower, onInboxChange: onChange)
        await vm.load()
        await vm.loadInbox()
        return vm
    }

    private func texts(_ vm: InboxLearnedRulesViewModel) throws -> [String] {
        try InboxLearnedRulesView(vm: vm).inspect().findAll(ViewType.Text.self).map { try $0.string() }
    }

    /// Skipped keeps the rules it had, so it is "rules" that removes one.
    func testLearnedRulesRemoveSavesTheRest() async throws {
        for state in ["skipped", "rules"] {
            let tower = RulesTower(state: state, words: Self.words, rules: [Self.colleague, Self.tickets, Self.broken])
            var reads = 0
            let vm = await opened(tower) { reads += 1 }
            XCTAssertEqual(vm.inboxRules, [Self.colleague, Self.tickets, Self.broken], state)

            await vm.removeInboxRule(Self.colleague)

            XCTAssertEqual(tower.saves, [.init(state: "rules", words: Self.words, revision: 7, rules: [Self.tickets, Self.broken])])
            XCTAssertEqual(tower.setup.rules, [Self.tickets, Self.broken], "the unreadable one stays as it is")
            XCTAssertEqual(tower.setup.words, Self.words)
            XCTAssertEqual(vm.inboxRules, [Self.tickets, Self.broken])
            XCTAssertNil(vm.inboxNote)
            XCTAssertEqual(reads, 1, "the setup is read again")

            await vm.removeInboxRule(Self.tickets)
            await vm.removeInboxRule(Self.broken)
            XCTAssertEqual(tower.setup.rules, [], "each on the revision read after the one before")
            XCTAssertTrue(vm.showsInbox)
            XCTAssertTrue(try texts(vm).contains("Inbox (0)"))
        }
    }

    func testLearnedRulesRemoveFailureKeepsTheRule() async throws {
        let tower = RulesTower(rules: [Self.colleague, Self.tickets])
        let vm = await opened(tower)
        tower.nextSave = .refused(TowerWriteError(Sample.down))

        await vm.removeInboxRule(Self.colleague)

        XCTAssertEqual(vm.inboxRules, [Self.colleague, Self.tickets])
        XCTAssertEqual(vm.inboxNote, Sample.down)
        let shown = try texts(vm)
        XCTAssertLessThan(try XCTUnwrap(shown.firstIndex(of: Sample.down)), try XCTUnwrap(shown.firstIndex(of: "Inbox (2)")))

        await vm.removeInboxRule(Self.colleague)
        XCTAssertEqual(vm.inboxRules, [Self.tickets])
        XCTAssertNil(vm.inboxNote)
    }

    func testLearnedRulesStaleRemoveShowsTheCurrentList() async throws {
        let tower = RulesTower(rules: [Self.colleague, Self.tickets])
        let vm = await opened(tower)
        tower.changeElsewhere(rules: [Self.tickets, Self.broken])

        await vm.removeInboxRule(Self.tickets)

        XCTAssertEqual(tower.setup.rules, [Self.tickets, Self.broken], "nothing is written over")
        XCTAssertEqual(vm.inboxRules, [Self.tickets, Self.broken])
        XCTAssertEqual(vm.inboxNote, Self.changed)
        XCTAssertTrue(try texts(vm).contains(Self.changed))

        // The current list can't be read: the old one does not stand for it.
        tower.changeElsewhere(rules: [Self.broken])
        tower.failsReadsAfterASave = true
        await vm.removeInboxRule(Self.tickets)
        XCTAssertEqual(vm.inboxNote, Self.changed)
        XCTAssertEqual(vm.inboxError, Sample.down)
        XCTAssertEqual(vm.inboxRules, [])
    }

    func testLearnedRulesInboxUnreadable() async throws {
        try await pool.write { db in
            try TestDatabase.insertLearnedRule(db, scopeKey: "channel:random", weight: -0.8, source: "user_rule")
            try TestDatabase.insertLearnedRule(
                db, scopeKey: "sender:colleague-a", weight: 0.6, source: "user_rule", ruleType: "source_boost")
        }
        let tower = RulesTower(rules: [Self.colleague])
        tower.getError = TowerWriteError(TowerText.unreadableAnswer)
        let vm = await opened(tower)

        XCTAssertEqual(vm.inboxError, "Watchtower sent an answer this app can't read.")
        XCTAssertEqual(vm.inboxRules, [])
        XCTAssertEqual([vm.mutes.count, vm.boosts.count], [1, 1])
        let shown = try texts(vm)
        for line in ["Inbox", "Watchtower sent an answer this app can't read.", "Mutes (1)", "Boosts (1)"] {
            XCTAssertTrue(shown.contains(line), line)
        }
        XCTAssertFalse(shown.contains("Inbox (0)"), "not read is not none")

        tower.getError = nil
        try InboxLearnedRulesView(vm: vm).inspect().find(button: "Try Again").tap()
        let isRead = await settles { vm.inboxRules == [Self.colleague] }
        XCTAssertTrue(isRead)
        XCTAssertNil(vm.inboxError)
    }

    func testLearnedRulesTryAgainIsOffWhileItReads() async throws {
        let tower = RulesTower(rules: [Self.colleague])
        tower.getError = TowerWriteError(Sample.down)
        let vm = await opened(tower)
        let isOff = { try InboxLearnedRulesView(vm: vm).inspect().find(button: "Try Again").isDisabled() }
        XCTAssertFalse(try isOff())

        let gate = HeldGate()
        defer { gate.release() }
        tower.getGate = gate
        let read = Task { await vm.loadInbox() }
        let isHeld = await settles { gate.isHolding }
        XCTAssertTrue(isHeld)
        XCTAssertTrue(try isOff())
        gate.release()
        await read.value
        XCTAssertFalse(try isOff(), "it failed again")
    }

    func testLearnedRulesAReadThatWorkedTakesTheFailureAway() async {
        let tower = RulesTower(rules: [Self.colleague, Self.tickets])
        let vm = await opened(tower)
        tower.nextSave = .refused(TowerWriteError(Sample.down))
        await vm.removeInboxRule(Self.colleague)
        tower.getError = TowerWriteError(Sample.down)
        await vm.loadInbox()
        XCTAssertEqual(vm.inboxNote, Sample.down, "that read failed")
        tower.getError = nil
        await vm.loadInbox()
        XCTAssertNil(vm.inboxNote)

        // A read asked for before the failure says nothing about it.
        let gate = HeldGate()
        defer { gate.release() }
        tower.getGate = gate
        let early = Task { await vm.loadInbox() }
        let isHeld = await settles { gate.isHolding }
        XCTAssertTrue(isHeld)
        tower.nextSave = .refused(TowerWriteError(Sample.down))
        await vm.removeInboxRule(Self.colleague)
        gate.release()
        await early.value
        XCTAssertEqual(vm.inboxNote, Sample.down)
    }

    /// "Look again" stands beside the list it speaks of, also when that list
    /// came only with Try Again.
    func testLearnedRulesChangedLineStaysForTheCurrentList() async {
        for failsFirst in [false, true] {
            let tower = RulesTower(rules: [Self.colleague, Self.tickets])
            let vm = await opened(tower)
            tower.changeElsewhere(rules: [Self.tickets])
            tower.failsReadsAfterASave = failsFirst
            await vm.removeInboxRule(Self.colleague)
            if failsFirst {
                XCTAssertEqual(vm.inboxError, Sample.down)
                tower.getError = nil
                await vm.loadInbox()
            }
            XCTAssertEqual(vm.inboxRules, [Self.tickets])
            XCTAssertEqual(vm.inboxNote, Self.changed)
            await vm.loadInbox()
            XCTAssertNil(vm.inboxNote, "a later read")
        }
    }

    func testLearnedRulesUnreadableRuleCanBeRemoved() async throws {
        let tower = RulesTower(rules: [Self.tickets, Self.broken])
        let vm = await opened(tower)
        XCTAssertTrue(try texts(vm).contains("This rule can't be read and does nothing"))

        let trash = try InboxLearnedRulesView(vm: vm).inspect().find(viewWithAccessibilityLabel: "Remove, Reactions in #release")
        try trash.button().tap()

        let isGone = await settles { vm.inboxRules == [Self.tickets] }
        XCTAssertTrue(isGone)
        XCTAssertEqual(tower.setup.rules, [Self.tickets])
    }

    func testLearnedRulesNoSectionBeforeSetup() async throws {
        let new = await opened(RulesTower(state: "new", rules: [Self.colleague]))
        let none = InboxLearnedRulesViewModel(db: pool)
        await none.loadInbox()
        for vm in [new, none] {
            XCTAssertFalse(vm.showsInbox)
            XCTAssertEqual(vm.inboxRules, [])
            XCTAssertNil(vm.inboxError)
            XCTAssertFalse(try texts(vm).contains { $0.hasPrefix("Inbox") })
        }
    }

    /// The save was made and its answer lost: the same press again is that
    /// save, and a press on another rule does not remove a second one unseen.
    func testLearnedRulesLostAnswerRemovesOneRule() async {
        for (second, left, note) in [(Self.colleague, [Self.tickets], nil), (Self.tickets, [Self.tickets], Self.changed)] {
            let tower = RulesTower(rules: [Self.colleague, Self.tickets])
            let vm = await opened(tower)
            tower.nextSave = .lostAnswer
            await vm.removeInboxRule(Self.colleague)
            XCTAssertEqual(vm.inboxRules, [Self.colleague, Self.tickets])

            await vm.removeInboxRule(second)
            XCTAssertEqual(tower.setup.rules, left)
            XCTAssertEqual(vm.inboxRules, left)
            XCTAssertEqual(vm.inboxNote, note)
        }
    }

    func testLearnedRulesOneRemovalAtATime() async throws {
        let tower = RulesTower(rules: [Self.colleague, Self.tickets])
        let vm = await opened(tower)
        let gate = HeldGate()
        defer { gate.release() }
        tower.saveGate = gate
        let first = Task { await vm.removeInboxRule(Self.colleague) }
        let isHeld = await settles { gate.isHolding }
        XCTAssertTrue(isHeld)
        for rule in [Self.colleague, Self.tickets] {
            let button = try InboxLearnedRulesView(vm: vm).inspect().find(viewWithAccessibilityLabel: "Remove, \(rule.label)")
            XCTAssertTrue(button.isDisabled())
            await vm.removeInboxRule(rule)
        }
        gate.release()
        await first.value
        await vm.removeInboxRule(Self.colleague) // a late press on a row that is gone
        XCTAssertEqual(tower.saves.count, 1)
        XCTAssertEqual(vm.inboxRules, [Self.tickets])
    }

    /// A read asked for before the removal answers after it.
    func testLearnedRulesLateReadDoesNotBringTheRuleBack() async {
        let tower = RulesTower(rules: [Self.colleague, Self.tickets])
        let vm = await opened(tower)
        let gate = HeldGate()
        defer { gate.release() }
        tower.getGate = gate
        let late = Task { await vm.loadInbox() }
        let isHeld = await settles { gate.isHolding }
        XCTAssertTrue(isHeld)
        await vm.removeInboxRule(Self.colleague)
        gate.release()
        await late.value
        XCTAssertEqual(vm.inboxRules, [Self.tickets])
    }

    /// From the Inbox tab: the pane gets the tower, and the setup's model hears
    /// of the removal without losing the owner's unsaved list and words.
    func testLearnedRulesRemovalKeepsTheUnsavedSetup() async throws {
        let sample = Sample(state: "rules", rules: [Self.colleague, Self.tickets])
        await sample.model.load()
        sample.model.remove(Self.colleague)
        sample.model.receive(words: "less of #release")
        let strip = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner())
        var tab = ActionStripActionsView(
            vm: strip, cheatSheetRows: [], feature: .off, isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in }, aux: .learnedRules)
        tab.learnedRulesDB = pool
        tab.setup = sample.model
        tab.inboxRulesTower = sample.tower
        let vm = try tab.inspect().find(InboxLearnedRulesView.self).actualView().vm
        await vm.loadInbox()

        await vm.removeInboxRule(Self.tickets)

        XCTAssertEqual(sample.tower.setup.rules, [Self.colleague])
        XCTAssertEqual(sample.model.savedRules, [Self.colleague], "read again")
        XCTAssertEqual(sample.model.rules, [Self.tickets], "the unsaved list")
        XCTAssertEqual(sample.model.words, "less of #release")
    }

    /// The tower changes with the model it belongs to.
    func testLearnedRulesTowerFollowsTheWorkspace() {
        let center = InboxSetupCenter()
        let (first, second) = (Sample(), Sample())
        center.attach(first.model, rulesTower: first.tower)
        XCTAssertTrue(center.rulesTower as? InboxSetupSample.Tower === first.tower)
        center.attach(second.model, rulesTower: second.tower)
        XCTAssertTrue(center.rulesTower as? InboxSetupSample.Tower === second.tower)
        center.attach(nil)
        XCTAssertNil(center.rulesTower)
    }
}

/// A tower that saves as Go does: an old revision is refused, the save made
/// last is answered again, and "skipped" leaves the rules alone.
@MainActor
private final class RulesTower: InboxSetupTower {
    struct Save: Equatable {
        var state: String
        var words: String
        var revision: Int64
        var rules: [InboxRule]
    }

    enum Answer {
        case refused(TowerWriteError)
        /// The save is made and its answer never comes.
        case lostAnswer
    }

    private(set) var setup: InboxSetupGetResponse
    var getError: TowerWriteError?
    var getGate: HeldGate?
    var saveGate: HeldGate?
    var nextSave: Answer?
    var failsReadsAfterASave = false
    private(set) var saves: [Save] = []
    private var lastMade: Save?

    init(state: String = "rules", words: String = "", rules: [InboxRule]) {
        setup = InboxSetupGetResponse(
            state: state, words: words, revision: 7, freshStart: "none", freshStartAt: 0, waiting: 0, hasData: true,
            rules: rules, guesses: [])
    }

    func get() async throws -> InboxSetupGetResponse {
        let answer = setup
        await getGate?.pass()
        if let getError { throw getError }
        return answer
    }

    func save(state: String, words: String, revision: Int64, rules: [InboxRule]) async throws {
        let request = Save(state: state, words: words, revision: revision, rules: rules)
        saves.append(request)
        let answer = nextSave
        nextSave = nil
        await saveGate?.pass()
        if failsReadsAfterASave { getError = TowerWriteError(InboxSetupSample.down) }
        if case .refused(let error) = answer { throw error }
        if request != lastMade {
            guard revision == setup.revision else { throw TowerWriteError("Refused.", code: .changed) }
            lastMade = request
            setup.state = state
            setup.words = words
            setup.revision += 1
            if state == "rules" { setup.rules = rules }
        }
        if case .lostAnswer = answer { throw TowerWriteError("No answer") }
    }

    func changeElsewhere(rules: [InboxRule]) {
        setup.rules = rules
        setup.revision += 1
    }
}
