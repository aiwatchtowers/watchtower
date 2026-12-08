import XCTest
import GRDB
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The letter and digit keys by position (spec §3.2, D14).
final class PhysicalKeyTests: XCTestCase {
    func testTableRoundTrips() {
        for label in "abcdefghijklmnopqrstuvwxyz0123456789" {
            let code = PhysicalKey.keyCode(label: label)
            XCTAssertNotNil(code, "\(label)")
            XCTAssertEqual(code.flatMap(PhysicalKey.label(keyCode:)), label)
        }
        XCTAssertEqual(PhysicalKey.label(keyCode: 2), "d", "kVK_ANSI_D")
        XCTAssertEqual(PhysicalKey.keyCode(label: "d"), 2)
        XCTAssertNil(PhysicalKey.label(keyCode: 49), "Space")
        XCTAssertNil(PhysicalKey.label(keyCode: 44), "Slash")
        XCTAssertNil(PhysicalKey.label(keyCode: 122), "F1")
        XCTAssertNil(PhysicalKey.keyCode(label: "в"), "a Cyrillic character has no key here")
    }

    func testComboDisplay() {
        XCTAssertEqual(KeyCombo.defaultLeader.display, "⌥Space")
        XCTAssertEqual(KeyCombo.quickCapture.display, "⌃⌥D")
        XCTAssertEqual(KeyCombo(keyCode: 44, modifiers: KeyCombo.command | KeyCombo.shift).display, "⇧⌘/")
    }
}

/// The key sequences and the leader in `UserDefaults` (spec §3.2, §6, §7).
@MainActor
final class AutomationKeySequencesTests: XCTestCase {
    private var defaults: UserDefaults!
    private var suite = ""
    private let path = "/tmp/acme/watchtower.db"

    override func setUp() async throws {
        try await super.setUp()
        suite = "AutomationKeySequencesTests.\(UUID().uuidString)"
        defaults = UserDefaults(suiteName: suite)
    }

    override func tearDown() async throws {
        defaults.removePersistentDomain(forName: suite)
        defaults = nil
        try await super.tearDown()
    }

    private func store(_ path: String? = nil) -> AutomationKeySequences {
        AutomationKeySequences(defaults: defaults, databasePath: path ?? self.path)
    }

    func testValidSequences() throws {
        let keys = store()
        for seq in ["r", "dt", "a1z"] {
            try keys.set(seq, for: 1, names: [:])
            XCTAssertEqual(keys.sequence(for: 1), seq)
        }
        try keys.set("D", for: 2, names: [:])
        XCTAssertEqual(keys.sequence(for: 2), "d", "upper case is normalised")
        for bad in ["", "abcd", "é", " ", "-"] {
            XCTAssertThrowsError(try keys.set(bad, for: 3, names: [:]), bad) { error in
                XCTAssertEqual(error as? KeySequenceError, .invalid, bad)
            }
        }
        XCTAssertNil(keys.sequence(for: 3), "nothing written on a refusal")
        try keys.set(nil, for: 2, names: [:])
        XCTAssertNil(keys.sequence(for: 2), "nil clears")
        XCTAssertEqual(KeySequenceError.invalid.message, "Use 1–3 letters or digits")
    }

    func testDuplicateAndPrefixRefused() throws {
        let keys = store()
        let names: [Int64: String] = [5: "Deploy test", 6: "Release"]
        try keys.set("dt", for: 5, names: names)

        XCTAssertThrowsError(try keys.set("dt", for: 6, names: names)) { error in
            XCTAssertEqual(error as? KeySequenceError, .duplicate(name: "Deploy test"))
            XCTAssertEqual((error as? KeySequenceError)?.message, "Already starts Deploy test")
        }
        XCTAssertThrowsError(try keys.set("d", for: 6, names: names)) { error in
            XCTAssertEqual(error as? KeySequenceError, .prefix(short: "d", long: "dt", name: "Deploy test"))
            XCTAssertEqual((error as? KeySequenceError)?.message, "d is the start of dt (Deploy test)")
        }
        XCTAssertThrowsError(try keys.set("dts", for: 6, names: names)) { error in
            XCTAssertEqual(error as? KeySequenceError, .prefix(short: "dt", long: "dts", name: "Deploy test"))
        }
        try keys.set("ds", for: 6, names: names)
        XCTAssertEqual(keys.all(), [5: "dt", 6: "ds"])
        try keys.set("dt", for: 5, names: names)
        XCTAssertEqual(keys.sequence(for: 5), "dt", "saving its own sequence again is no clash")
    }

    func testDeletedAutomationIsPruned() throws {
        let keys = store()
        let other = store("/tmp/other/watchtower.db")
        try keys.set("a", for: 5, names: [:])
        try keys.set("b", for: 6, names: [:])
        try other.set("c", for: 6, names: [:])

        keys.prune(keeping: [5], listed: [5])
        XCTAssertEqual(keys.all(), [5: "a"])
        XCTAssertEqual(other.all(), [6: "c"], "another database's keys are untouched")
    }

    /// A removed row (`removed_at`, undone when its file comes back) keeps its
    /// sequence stored but inactive: it neither runs nor blocks another's.
    func testRemovedRowKeepsKeysInactive() throws {
        let keys = store()
        try keys.set("dt", for: 5, names: [:])
        try keys.set("x", for: 7, names: [:])
        var changes = 0
        keys.onActiveChange = { changes += 1 }
        keys.prune(keeping: [5, 6, 7], listed: [6])
        XCTAssertEqual(changes, 1, "the active set changed without a defaults write")
        keys.prune(keeping: [5, 6, 7], listed: [6])
        XCTAssertEqual(changes, 1, "nothing changed")
        XCTAssertEqual(keys.sequence(for: 7), "x", "kept for a restore")
        XCTAssertEqual(keys.all(), [:], "a removed recipe does not run")
        keys.prune(keeping: [5, 6, 7], listed: [6, 7])
        XCTAssertEqual(keys.all(), [7: "x"], "restored with its keys")
        XCTAssertEqual(changes, 2)
    }

    /// A removed holder found live again at save time (`isLive`)
    /// blocks like a listed one; its keys stay.
    func testHolderLiveAgainRefuses() throws {
        let keys = store()
        try keys.set("dt", for: 5, names: [:])
        keys.prune(keeping: [5, 6], listed: [6])
        keys.isLive = { $0 == 5 }
        XCTAssertThrowsError(try keys.set("d", for: 6, names: [5: "Deploy test"])) { error in
            XCTAssertEqual(error as? KeySequenceError, .prefix(short: "d", long: "dt", name: "Deploy test"))
        }
        XCTAssertEqual(keys.sequence(for: 5), "dt")
        XCTAssertNil(keys.sequence(for: 6))
        keys.isLive = { _ in false }
        try keys.set("d", for: 6, names: [:])
        XCTAssertNil(keys.sequence(for: 5), "still removed: dropped")
    }

    /// Every clashing holder is checked now, not only the last prune's
    /// removed rows: one removed since then (`isLive` false) loses its keys;
    /// one live blocks.
    func testHolderRemovedSinceLastPruneIsDropped() throws {
        let keys = store()
        try keys.set("dt", for: 5, names: [:])
        keys.isLive = { $0 != 5 }
        try keys.set("d", for: 6, names: [:])
        XCTAssertNil(keys.sequence(for: 5), "removed meanwhile: dropped")
        XCTAssertEqual(keys.sequence(for: 6), "d")

        keys.isLive = { _ in true }
        XCTAssertThrowsError(try keys.set("dx", for: 7, names: [6: "Deploy"])) { error in
            XCTAssertEqual(error as? KeySequenceError, .prefix(short: "d", long: "dx", name: "Deploy"))
        }
    }

    /// A failed liveness read refuses the save; both bindings stay as they were.
    func testLivenessReadErrorRefusesSave() throws {
        struct ReadError: Error {}
        let keys = store()
        try keys.set("dt", for: 5, names: [:])
        keys.prune(keeping: [5, 6], listed: [6])
        keys.isLive = { _ in throw ReadError() }
        XCTAssertThrowsError(try keys.set("d", for: 6, names: [:])) { error in
            XCTAssertEqual(error as? KeySequenceError, .readFailed)
            XCTAssertEqual((error as? KeySequenceError)?.message, "Couldn't check the other automations' keys — try again")
        }
        XCTAssertEqual(keys.sequence(for: 5), "dt")
        XCTAssertNil(keys.sequence(for: 6))
    }

    /// A database path may hold `|`: another database's key whose path starts
    /// with this one's is not this database's (matched at the last `|`, exactly).
    func testOtherDatabaseWithBarInPathIsNotOurs() throws {
        let other = "\(path)|backup/watchtower.db"
        defaults.set(["\(other)|7": "x"], forKey: AutomationKeySequences.sequencesKey)
        let keys = store()
        XCTAssertEqual(keys.all(), [:])
        try keys.set("ab", for: 5, names: [:])
        keys.prune(keeping: [5], listed: [5])
        let raw = defaults.dictionary(forKey: AutomationKeySequences.sequencesKey) as? [String: String]
        XCTAssertEqual(raw, ["\(path)|5": "ab", "\(other)|7": "x"], "the other database's key survives save and prune")
        XCTAssertEqual(store(other).all(), [7: "x"])
    }

    /// Only canonical keys count (`<path>|5`); `|05`, `|+5`, `| 5` are
    /// ignored and dropped on the next write, so a delete by id always matches.
    func testNonCanonicalKeysAreDropped() throws {
        defaults.set(["\(path)|05": "a", "\(path)|+5": "b", "\(path)| 5": "c", "\(path)|7": "x"],
                     forKey: AutomationKeySequences.sequencesKey)
        let keys = store()
        XCTAssertEqual(keys.all(), [7: "x"])
        try keys.set("ab", for: 5, names: [:])
        let raw = defaults.dictionary(forKey: AutomationKeySequences.sequencesKey) as? [String: String]
        XCTAssertEqual(raw, ["\(path)|5": "ab", "\(path)|7": "x"])
        try keys.set(nil, for: 5, names: [:])
        XCTAssertEqual(keys.all(), [7: "x"])
    }

    /// The owner's newer choice wins: saving `d` for 6 drops the clashing
    /// `dt` a removed row (5) kept, so restoring 5 leaves 6 its `d`.
    func testNewerChoiceDropsRemovedRowsClash() throws {
        let keys = store()
        try keys.set("dt", for: 5, names: [:])
        keys.prune(keeping: [5, 6], listed: [6])
        try keys.set("d", for: 6, names: [:])
        XCTAssertNil(keys.sequence(for: 5), "the removed row's clashing keys are dropped")
        keys.prune(keeping: [5, 6], listed: [5, 6])
        XCTAssertEqual(keys.all(), [6: "d"])
        XCTAssertNil(keys.sequence(for: 5))
    }

    func testLeaderDefaultsAndOff() throws {
        let keys = store()
        XCTAssertEqual(keys.leader, .defaultLeader, "absent = ⌥Space")

        try keys.setLeader(nil)
        XCTAssertNil(keys.leader)
        XCTAssertEqual(defaults.string(forKey: AutomationKeySequences.leaderKey), "off")

        XCTAssertThrowsError(try keys.setLeader(.quickCapture)) { error in
            XCTAssertEqual(error as? KeySequenceError, .reservedLeader)
            XCTAssertEqual((error as? KeySequenceError)?.message, "Used by Watchtower")
        }
        let palette = KeyCombo(keyCode: 15, modifiers: KeyCombo.control | KeyCombo.command)
        let draftColumn = KeyCombo(keyCode: 29, modifiers: KeyCombo.option | KeyCombo.command)
        let menuSave = KeyCombo(keyCode: 1, modifiers: KeyCombo.command)
        let chatNumber = KeyCombo(keyCode: 20, modifiers: KeyCombo.command) // ⌘3 of "⌘1–⌘9"
        for reserved in [palette, draftColumn, menuSave, chatNumber] {
            XCTAssertThrowsError(try keys.setLeader(reserved), reserved.display) { error in
                XCTAssertEqual(error as? KeySequenceError, .reservedLeader)
            }
        }
        XCTAssertThrowsError(try keys.setLeader(KeyCombo(keyCode: 0, modifiers: 0))) { error in
            XCTAssertEqual(error as? KeySequenceError, .leaderNeedsModifier)
            XCTAssertEqual((error as? KeySequenceError)?.message, "Use ⌘, ⌃ or ⌥ with a key")
        }
        XCTAssertThrowsError(try keys.setLeader(KeyCombo(keyCode: 0, modifiers: KeyCombo.shift))) { error in
            XCTAssertEqual(error as? KeySequenceError, .leaderNeedsModifier, "⇧ alone is not enough")
        }
        XCTAssertNil(keys.leader, "a refusal keeps the leader as it was")

        for system in AutomationKeySequences.systemChords {
            let combo = try XCTUnwrap(AutomationKeySequences.chords(system).first, system)
            XCTAssertThrowsError(try keys.setLeader(combo), system) { error in
                XCTAssertEqual(error as? KeySequenceError, .reservedBySystem)
                XCTAssertEqual((error as? KeySequenceError)?.message, "Used by macOS")
            }
        }
        let help = KeyCombo(keyCode: 44, modifiers: KeyCombo.command | KeyCombo.shift) // ⌘? = ⇧⌘/
        XCTAssertThrowsError(try keys.setLeader(help)) { error in
            XCTAssertEqual(error as? KeySequenceError, .reservedLeader)
        }

        let copy = KeyCombo(keyCode: 8, modifiers: KeyCombo.command) // ⌘C, a standard menu equivalent
        XCTAssertThrowsError(try keys.setLeader(copy)) { error in
            XCTAssertEqual(error as? KeySequenceError, .reservedLeader)
        }

        let custom = KeyCombo(keyCode: 40, modifiers: KeyCombo.control | KeyCombo.option) // ⌃⌥K
        let withMenu = AutomationKeySequences(defaults: defaults, databasePath: path) { [custom] }
        XCTAssertThrowsError(try withMenu.setLeader(custom), "one of the app's menu items uses it") { error in
            XCTAssertEqual(error as? KeySequenceError, .reservedLeader)
        }
        try keys.setLeader(custom)
        XCTAssertEqual(keys.leader, custom)
        try keys.setLeader(.defaultLeader)
        XCTAssertEqual(keys.leader, .defaultLeader)
    }

    /// Every standard menu and system chord parses (an unparsed one would refuse nothing).
    func testReservedChordListsParse() {
        for chord in AutomationKeySequences.standardMenuChords + AutomationKeySequences.systemChords {
            XCTAssertEqual(AutomationKeySequences.chords(chord).count, 1, chord)
        }
    }

    /// A saved leader is read as saved, even one the rules now refuse (the
    /// controller shows it refused); only an unreadable value reads as ⌥Space.
    func testStoredLeaderIsNeverSubstituted() {
        let plainA = KeyCombo(keyCode: 0, modifiers: 0)
        defaults.set(#"{"keyCode":0,"modifiers":0}"#, forKey: AutomationKeySequences.leaderKey)
        XCTAssertEqual(store().leader, plainA, "read as saved")
        XCTAssertThrowsError(try store().validateLeader(plainA)) { error in
            XCTAssertEqual(error as? KeySequenceError, .leaderNeedsModifier)
        }
        defaults.set(#"{"keyCode":2,"modifiers":6144}"#, forKey: AutomationKeySequences.leaderKey) // ⌃⌥D
        XCTAssertEqual(store().leader, .quickCapture)
        defaults.set("garbage", forKey: AutomationKeySequences.leaderKey)
        XCTAssertEqual(store().leader, .defaultLeader)
    }

    /// The save check sees every stored sequence, an inactive hand-edited
    /// one too: `a` (9) lost to `ab` (5), yet `ac` still clashes with it.
    func testSaveChecksInactiveEntries() {
        defaults.set(["\(path)|5": "ab", "\(path)|9": "a"], forKey: AutomationKeySequences.sequencesKey)
        let keys = store()
        XCTAssertEqual(keys.all(), [5: "ab"])
        XCTAssertThrowsError(try keys.set("ac", for: 7, names: [9: "Archive"])) { error in
            XCTAssertEqual(error as? KeySequenceError, .prefix(short: "a", long: "ac", name: "Archive"))
        }
        XCTAssertNil(keys.sequence(for: 7))
    }

    func testHandEditedDuplicateKeepsLowestID() {
        defaults.set(["\(path)|9": "r", "\(path)|5": "r", "\(path)|7": "rx", "\(path)|x": "q", "\(path)|8": "??"],
                     forKey: AutomationKeySequences.sequencesKey)
        let keys = store()
        XCTAssertEqual(keys.all(), [5: "r"], "the lowest id keeps it; the malformed entries are ignored")
        let names: [Int64: String] = [5: "Release"]
        XCTAssertEqual(keys.conflict(for: 9, names: names), .duplicate(name: "Release"))
        XCTAssertEqual(keys.conflict(for: 7, names: names), .prefix(short: "r", long: "rx", name: "Release"))
        XCTAssertNil(keys.conflict(for: 5, names: names))
        XCTAssertEqual(keys.sequence(for: 9), "r", "the losing entry stays stored")
    }

    /// The list's read prunes the sequences of automations whose row is
    /// gone, and of removed recipes (`removed_at`; their row stays).
    func testViewModelReadPrunesDeletedAutomations() async throws {
        let (pool, dbPath) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: dbPath) }
        let (kept, gone, removed) = try await pool.write { db -> (Int64, Int64, Int64) in
            (try TestDatabase.insertAutomation(db, slug: "a", name: "A"),
             try TestDatabase.insertAutomation(db, slug: "b", name: "B"),
             try TestDatabase.insertAutomation(db, slug: "c", name: "C"))
        }
        let keys = store(dbPath)
        try keys.set("a", for: kept, names: [:])
        try keys.set("b", for: gone, names: [:])
        try keys.set("c", for: removed, names: [:])
        try await pool.write { db in
            try db.execute(sql: "DELETE FROM automations WHERE id = ?", arguments: [gone])
            try db.execute(sql: "UPDATE automations SET removed_at = '2026-12-01T09:00:00Z' WHERE id = ?",
                           arguments: [removed])
        }
        let noSleep: (Duration) async -> Void = { _ in }
        let vm = AutomationsViewModel(dbPool: pool, cli: AutomationsCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      sleep: noSleep)
        vm.keySequences = keys
        XCTAssertEqual(keys.all().count, 3, "attaching reads nothing (it comes before start)")
        vm.refresh()
        XCTAssertEqual(keys.all(), [kept: "a"], "the first read prunes")
        let removedState = try await pool.read { db in
            (try AutomationQueries.isLive(db, id: removed), try AutomationQueries.isLive(db, id: kept),
             try AutomationQueries.isLive(db, id: gone))
        }
        XCTAssertFalse(removedState.0, "removed")
        XCTAssertTrue(removedState.1)
        XCTAssertFalse(removedState.2, "no such row")
        XCTAssertNil(keys.sequence(for: gone), "a deleted row loses its keys")
        XCTAssertEqual(keys.sequence(for: removed), "c", "a removed row keeps them, inactive")

        try await pool.write { db in
            try db.execute(sql: "UPDATE automations SET removed_at = NULL WHERE id = ?", arguments: [removed])
        }
        vm.refresh()
        XCTAssertEqual(keys.all(), [kept: "a", removed: "c"], "the restored recipe runs by its keys again")
    }

    // MARK: - Recording

    private func recorder(_ id: Int64, clock: ConnectTestClock, names: [Int64: String] = [:]) -> KeySequenceRecorder {
        KeySequenceRecorder(automationID: id, sequences: store(), names: { names }, clock: clock)
    }

    /// D14: the recorder sees key codes only — 2 and 17 are `d` `t` whatever
    /// the layout typed (`в`, `е` on a Russian one).
    func testPhysicalKeysIgnoreLayout() {
        let clock = ConnectTestClock()
        let rec = recorder(5, clock: clock)
        rec.start()
        rec.press(keyCode: 2)
        rec.press(keyCode: 17)
        rec.finish()
        XCTAssertEqual(store().sequence(for: 5), "dt")
        XCTAssertFalse(rec.isRecording)

        rec.start()
        rec.press(keyCode: 44) // Slash
        XCTAssertEqual(rec.error, .notLetterOrDigit)
        XCTAssertEqual(rec.keys, "/")
        XCTAssertFalse(rec.isRecording)
        XCTAssertEqual(store().sequence(for: 5), "dt", "a refused key saves nothing")
    }

    /// A key held with ⌘/⌃/⌥ is refused, never saved as the plain key; a
    /// held letter's repeats are one key.
    func testChordRefusedAndRepeatIgnored() {
        let rec = recorder(5, clock: ConnectTestClock())
        rec.start()
        rec.press(keyCode: 2, modifiers: KeyCombo.command) // ⌘D
        XCTAssertEqual(rec.error, .notLetterOrDigit)
        XCTAssertEqual(rec.keys, "⌘D")
        XCTAssertFalse(rec.isRecording)
        XCTAssertNil(store().sequence(for: 5))

        rec.start()
        rec.press(keyCode: 2)
        rec.press(keyCode: 2, isRepeat: true)
        rec.press(keyCode: 2, isRepeat: true)
        rec.finish()
        XCTAssertEqual(store().sequence(for: 5), "d")
    }

    /// Only an unmodified ↩ saves and an unmodified Esc cancels; ⌃⌥↩ is a
    /// refused chord (the partial sequence is not saved); repeats go first.
    func testRecorderCommandsNeedNoModifiers() {
        let rec = recorder(5, clock: ConnectTestClock())
        rec.start()
        rec.handle(keyCode: 17, modifiers: 0, isRepeat: false) // t
        rec.handle(keyCode: 36, modifiers: KeyCombo.control | KeyCombo.option, isRepeat: false)
        XCTAssertEqual(rec.error, .notLetterOrDigit)
        XCTAssertFalse(rec.isRecording)
        XCTAssertNil(store().sequence(for: 5), "the partial `t` is not saved")

        rec.start()
        rec.handle(keyCode: 17, modifiers: 0, isRepeat: false)
        rec.handle(keyCode: 36, modifiers: 0, isRepeat: true)
        XCTAssertTrue(rec.isRecording, "a repeated ↩ is ignored")
        rec.handle(keyCode: 36, modifiers: 0, isRepeat: false)
        XCTAssertEqual(store().sequence(for: 5), "t")

        rec.start()
        rec.handle(keyCode: 53, modifiers: KeyCombo.option, isRepeat: false) // ⌥Esc
        XCTAssertEqual(rec.error, .notLetterOrDigit, "a modified Esc is a chord, not cancel")
        rec.start()
        rec.handle(keyCode: 53, modifiers: 0, isRepeat: false)
        XCTAssertFalse(rec.isRecording)
        XCTAssertNil(rec.error)
    }

    func testPauseEndsRecording() async {
        let clock = ConnectTestClock()
        let rec = recorder(5, clock: clock)
        rec.start()
        rec.press(keyCode: 13) // w
        _ = await clock.sleepers(1, orAnswer: [Task<Int, Never>]())
        clock.advance(by: .milliseconds(1400))
        XCTAssertTrue(rec.isRecording, "not yet")
        rec.press(keyCode: 15) // r: the pause starts over
        _ = await clock.sleepers(1, orAnswer: [Task<Int, Never>]())
        clock.advance(by: .milliseconds(1400))
        XCTAssertTrue(rec.isRecording)
        clock.advance(by: .milliseconds(100))
        await rec.pauseTask?.value
        XCTAssertFalse(rec.isRecording)
        XCTAssertEqual(store().sequence(for: 5), "wr")
    }

    func testThirdKeyEndsAndEscCancels() {
        let clock = ConnectTestClock()
        let rec = recorder(5, clock: clock)
        rec.start()
        rec.press(keyCode: 0)
        rec.press(keyCode: 18)
        rec.press(keyCode: 6)
        XCTAssertFalse(rec.isRecording, "three keys end it")
        XCTAssertEqual(store().sequence(for: 5), "a1z")

        rec.start()
        rec.press(keyCode: 15)
        rec.cancel()
        XCTAssertEqual(store().sequence(for: 5), "a1z", "Esc saves nothing")
        XCTAssertEqual(clock.sleeperCount, 0, "no timer left")

        rec.clear()
        XCTAssertNil(store().sequence(for: 5))
    }

    func testClashShownWithHolderName() throws {
        try store().set("dt", for: 5, names: [:])
        let rec = recorder(6, clock: ConnectTestClock(), names: [5: "Deploy test"])
        rec.start()
        rec.press(keyCode: 2)
        rec.finish()
        XCTAssertEqual(rec.error, .prefix(short: "d", long: "dt", name: "Deploy test"))
        XCTAssertNil(store().sequence(for: 6))
        let state = AutomationKeysRowState.make(sequence: nil, conflict: nil, recording: false, recorded: rec.keys,
                                                error: rec.error, leader: .active(.defaultLeader))
        XCTAssertEqual(state.chips, "d")
        XCTAssertEqual(state.notice, .warning("d is the start of dt (Deploy test)"))
    }

    func testKeysRowStates() {
        let leader = LeaderStatus.active(.defaultLeader)
        let set = AutomationKeysRowState.make(sequence: "wr", conflict: nil, recording: false, recorded: "",
                                              error: nil, leader: leader)
        XCTAssertEqual(set, AutomationKeysRowState(chips: "w r", leader: "⌥Space", isRecording: false, notice: nil,
                                                   canClear: true))
        let recording = AutomationKeysRowState.make(sequence: nil, conflict: nil, recording: true, recorded: "dt",
                                                    error: nil, leader: leader)
        XCTAssertEqual(recording.chips, "d t ▏")
        XCTAssertEqual(recording.notice, .hint("Press up to 3 keys · ↩ done · esc cancel"))
        let taken = AutomationKeysRowState.make(sequence: "wr", conflict: nil, recording: false, recorded: "",
                                                error: nil, leader: .taken(.defaultLeader))
        XCTAssertNil(taken.leader)
        XCTAssertEqual(taken.notice, .warning("⌥Space is taken by another app — change the leader in Settings"))
        let off = AutomationKeysRowState.make(sequence: "wr", conflict: nil, recording: false, recorded: "",
                                              error: nil, leader: .off)
        XCTAssertEqual(off.notice, .warning("The leader key is off — turn it on in Settings"))
        let clash = AutomationKeysRowState.make(sequence: "r", conflict: .duplicate(name: "Release"), recording: false,
                                                recorded: "", error: nil, leader: leader)
        XCTAssertEqual(clash.notice, .warning("Already starts Release"))
        XCTAssertEqual(LeaderStatus.taken(.defaultLeader).settingsNotice, "Taken by another app — record another")
        XCTAssertNil(LeaderStatus.off.settingsNotice)
    }
}
