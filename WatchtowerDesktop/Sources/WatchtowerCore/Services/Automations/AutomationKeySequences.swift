import Foundation

/// A global hotkey: a Carbon virtual key code and Carbon modifier mask
/// (`cmdKey`, `optionKey`, …, written out so WatchtowerCore needs no Carbon).
package struct KeyCombo: Codable, Equatable, Hashable, Sendable {
    package static let command: UInt32 = 0x100
    package static let shift: UInt32 = 0x200
    package static let option: UInt32 = 0x800
    package static let control: UInt32 = 0x1000

    /// ⌥Space (`kVK_Space`, `optionKey`).
    package static let defaultLeader = Self(keyCode: 49, modifiers: option)
    /// Quick Capture's ⌃⌥D (`kVK_ANSI_D`).
    package static let quickCapture = Self(keyCode: 2, modifiers: control | option)

    package let keyCode: UInt32
    package let modifiers: UInt32

    package init(keyCode: UInt32, modifiers: UInt32) {
        self.keyCode = keyCode
        self.modifiers = modifiers
    }

    /// The Carbon mask of the given modifier keys.
    package static func modifiers(command: Bool, option: Bool, control: Bool, shift: Bool) -> UInt32 {
        (command ? Self.command : 0) | (option ? Self.option : 0) | (control ? Self.control : 0) | (shift ? Self.shift : 0)
    }

    /// At least one of ⌘ ⌃ ⌥: a leader without one would eat a plain key everywhere.
    package var hasCommandControlOrOption: Bool {
        modifiers & (Self.command | Self.control | Self.option) != 0
    }

    /// "⌥Space", "⌃⌥D", in the menus' order ⌃ ⌥ ⇧ ⌘.
    package var display: String {
        var text = ""
        if modifiers & Self.control != 0 { text += "⌃" }
        if modifiers & Self.option != 0 { text += "⌥" }
        if modifiers & Self.shift != 0 { text += "⇧" }
        if modifiers & Self.command != 0 { text += "⌘" }
        return text + Self.keyName(UInt16(truncatingIfNeeded: keyCode))
    }

    /// A key's name as the menus print it ("D", "Space", "/"); "Key 99" for a key without one.
    package static func keyName(_ keyCode: UInt16) -> String {
        if let label = PhysicalKey.label(keyCode: keyCode) { return String(label).uppercased() }
        if let name = names[keyCode] { return name }
        return "Key \(keyCode)"
    }

    /// The key code of a name `keyName` prints (a letter in either case); nil for an unknown one.
    package static func keyCode(name: String) -> UInt16? {
        if name.count == 1, let char = name.lowercased().first, let code = PhysicalKey.keyCode(label: char) { return code }
        return names.first { $0.value == name }?.key ?? aliases[name]
    }

    private static let names: [UInt16: String] = [
        49: "Space", 36: "Return", 48: "Tab", 53: "Esc", 51: "⌫",
        44: "/", 43: ",", 47: ".", 33: "[", 30: "]", 41: ";", 39: "'", 42: "\\", 50: "`", 27: "-", 24: "=",
        123: "←", 124: "→", 125: "↓", 126: "↑",
        117: "⌦", 115: "Home", 119: "End", 116: "Page Up", 121: "Page Down",
        122: "F1", 120: "F2", 99: "F3", 118: "F4", 96: "F5", 97: "F6",
        98: "F7", 100: "F8", 101: "F9", 109: "F10", 103: "F11", 111: "F12"
    ]
    private static let aliases: [String: UInt16] = ["Enter": 76]
}

/// The letter and digit keys by position (D14): their ANSI key codes
/// (`kVK_ANSI_A`… `kVK_ANSI_9`) and US-layout labels. A Russian (or any)
/// layout presses the same codes, so a sequence matches whatever the
/// layout types; every other key has no label.
package enum PhysicalKey {
    private static let table: [(UInt16, Character)] = [
        (0, "a"), (11, "b"), (8, "c"), (2, "d"), (14, "e"), (3, "f"), (5, "g"), (4, "h"), (34, "i"),
        (38, "j"), (40, "k"), (37, "l"), (46, "m"), (45, "n"), (31, "o"), (35, "p"), (12, "q"), (15, "r"),
        (1, "s"), (17, "t"), (32, "u"), (9, "v"), (13, "w"), (7, "x"), (16, "y"), (6, "z"),
        (29, "0"), (18, "1"), (19, "2"), (20, "3"), (21, "4"), (23, "5"), (22, "6"), (26, "7"), (28, "8"), (25, "9")
    ]
    private static let labels = Dictionary(uniqueKeysWithValues: table)
    private static let codes = Dictionary(uniqueKeysWithValues: table.map { ($1, $0) })

    package static func label(keyCode: UInt16) -> Character? { labels[keyCode] }
    package static func keyCode(label: Character) -> UInt16? { codes[label] }
}

/// Why a key sequence or a leader was refused; `message` is shown under the row.
package enum KeySequenceError: Error, Equatable, Sendable {
    case invalid
    case notLetterOrDigit
    case leaderNeedsModifier
    case duplicate(name: String)
    /// `short` starts `long`, held by `name` (one of the two is the one being saved).
    case prefix(short: String, long: String, name: String)
    case reservedLeader
    /// A chord macOS itself takes (app switcher, Spotlight, input sources).
    case reservedBySystem
    /// The automations could not be read to check a clash: nothing saved.
    case readFailed

    package var message: String {
        switch self {
        case .invalid: "Use 1–3 letters or digits"
        case .notLetterOrDigit: "Use letter and digit keys"
        case .leaderNeedsModifier: "Use ⌘, ⌃ or ⌥ with a key"
        case let .duplicate(name): "Already starts \(name)"
        case let .prefix(short, long, name): "\(short) is the start of \(long) (\(name))"
        case .reservedLeader: "Used by Watchtower"
        case .reservedBySystem: "Used by macOS"
        case .readFailed: "Couldn't check the other automations' keys — try again"
        }
    }

    /// `message` inside a sentence ("⌥Space is used by Watchtower").
    package var lowercasedMessage: String {
        message.prefix(1).lowercased() + message.dropFirst()
    }
}

/// The automation key launcher's settings (spec §3.2, D11, D14), in
/// `UserDefaults`: the leader (`automations.leaderKey`, a `KeyCombo` JSON
/// string or `"off"`, absent = ⌥Space) and the key sequences
/// (`automations.keySequences`, `<database path>|<automation id>` → US
/// labels such as `"dt"`, keyed like `AutomationFailureWatch`). The card's
/// Keys row and the Settings leader row write them; the launcher and the
/// hotkey registry re-read on the defaults' change.
package final class AutomationKeySequences {
    package static let sequencesKey = "automations.keySequences"
    package static let leaderKey = "automations.leaderKey"
    static let offValue = "off"
    package static let maxLength = 3

    /// Watchtower's own chords, refused as a leader: Quick Capture, the
    /// Run Automation palette, the editor's draft column and every chord
    /// Help › Keyboard Shortcuts lists.
    package static let reservedLeaders: Set<KeyCombo> = {
        var combos: Set<KeyCombo> = [
            .quickCapture,
            KeyCombo(keyCode: 15, modifiers: KeyCombo.control | KeyCombo.command), // ⌃⌘R
            KeyCombo(keyCode: 29, modifiers: KeyCombo.option | KeyCombo.command) // ⌥⌘0
        ]
        for area in KeyboardShortcutCatalog.areas {
            for entry in area.entries { combos.formUnion(chords(entry.keys)) }
        }
        return combos.union(standardMenuLeaders)
    }()

    /// The standard macOS menu key equivalents (Edit, File, Window, app
    /// menu, Help's ⌘? = ⇧⌘/): refused even when the menus are not read (`menuShortcuts`).
    package static let standardMenuChords = [
        "⌘C", "⌘V", "⌘X", "⌘A", "⌘Z", "⇧⌘Z", "⌘W", "⌥⌘W", "⌘Q", "⌥⌘Q", "⌘H", "⌥⌘H", "⌘M", "⌥⌘M",
        "⌘N", "⇧⌘N", "⌘O", "⌘S", "⇧⌘S", "⌥⌘S", "⌘P", "⇧⌘P", "⌘F", "⌥⌘F", "⌃⌘F", "⌘G", "⇧⌘G", "⌘E",
        "⌘,", "⌘`", "⇧⌘`", "⌘T", "⌘R", "⌘B", "⌘I", "⌘U", "⌘L", "⌘D", "⌘K", "⌘/", "⇧⌘/", "⌘.",
        "⌘[", "⌘]", "⌘=", "⌘-", "⌘0", "⌘Return"
    ]
    package static let standardMenuLeaders: Set<KeyCombo> = Set(standardMenuChords.flatMap(chords))

    /// Chords macOS takes before any app (the app switcher, Spotlight, input
    /// sources): refused as "Used by macOS".
    package static let systemChords = ["⌘Tab", "⇧⌘Tab", "⌘Space", "⌃Space", "⌃⌘Space", "⌥⌘Space"]
    package static let systemLeaders: Set<KeyCombo> = Set(systemChords.flatMap(chords))

    private let defaults: UserDefaults
    private let databasePath: String
    private let prefix: String
    /// The app's menu key equivalents, read when a leader is checked (the App reads `NSApp.mainMenu`).
    private let menuShortcuts: () -> Set<KeyCombo>
    /// Rows set aside (`removed_at`) at the last `prune`: their sequences stay
    /// stored (a restored recipe gets them back) but neither run nor block another's.
    private var removedIDs: Set<Int64> = []
    /// Called when a `prune` changes which sequences are active without writing
    /// the defaults (a recipe removed or restored), so an open launcher re-reads.
    package var onActiveChange: (() -> Void)?
    /// A fresh read at save time of whether a row exists unremoved: a removed
    /// holder's clashing sequence is dropped only while it is not live again.
    /// The App reads the database; a read error refuses the save (`readFailed`).
    package var isLive: ((Int64) throws -> Bool)?

    package init(defaults: UserDefaults, databasePath: String, menuShortcuts: @escaping () -> Set<KeyCombo> = { [] }) {
        self.defaults = defaults
        self.databasePath = databasePath
        prefix = "\(databasePath)|"
        self.menuShortcuts = menuShortcuts
    }

    // MARK: - Sequences

    /// The sequence stored for `id`, active or not (a hand-edited clash keeps it stored).
    package func sequence(for id: Int64) -> String? {
        stored()[id]
    }

    /// The active sequences: on a hand-edited duplicate or prefix pair the
    /// lowest automation id keeps its sequence.
    package func all() -> [Int64: String] {
        var active: [Int64: String] = [:]
        for (id, seq) in live().sorted(by: { $0.key < $1.key })
        where Self.clash(seq, with: active, names: [:]) == nil {
            active[id] = seq
        }
        return active
    }

    /// Why `id`'s stored sequence is not active (a hand-edited clash); nil when it is or there is none.
    package func conflict(for id: Int64, names: [Int64: String]) -> KeySequenceError? {
        guard let seq = sequence(for: id) else { return nil }
        let active = all()
        guard active[id] == nil else { return nil }
        return Self.clash(seq, with: active, names: names)
    }

    /// Saves (or with nil clears) `id`'s sequence. Refused, nothing written:
    /// not 1–3 letters or digits, the sequence of another automation, or a
    /// prefix of one either way — checked against every stored sequence, a
    /// hand-edited inactive one too. A removed row's sequence does not block
    /// it: one that clashes is dropped (the newer choice wins over a recipe
    /// that may come back) — unless `isLive` finds the row live again,
    /// which refuses as usual. `names` names the holder in the message.
    /// Non-canonical stored keys (`|05`, `|+5`) are dropped on the write.
    package func set(_ seq: String?, for id: Int64, names: [Int64: String]) throws(KeySequenceError) {
        var map = writableMap()
        guard let seq else {
            if map.removeValue(forKey: key(id)) != nil { defaults.set(map, forKey: Self.sequencesKey) }
            return
        }
        let normal = try Self.normalized(seq)
        var others = live()
        others[id] = nil
        if let error = Self.clash(normal, with: others, names: names) { throw error }
        let removedClashes = stored().filter { other, held in
            other != id && removedIDs.contains(other) && Self.clash(normal, with: [other: held], names: [:]) != nil
        }
        for (other, held) in removedClashes.sorted(by: { $0.key < $1.key }) {
            let live: Bool
            do {
                live = try isLive?(other) ?? false
            } catch {
                NSLog("AutomationKeySequences: liveness of automation %lld unreadable: %@", other, String(describing: error))
                throw KeySequenceError.readFailed
            }
            if live, let error = Self.clash(normal, with: [other: held], names: names) { throw error }
        }
        removedClashes.keys.forEach { map.removeValue(forKey: key($0)) }
        map[key(id)] = normal
        defaults.set(map, forKey: Self.sequencesKey)
    }

    /// Drops the sequences of automation rows gone from this database (`ids`:
    /// every row, removed ones included — `removed_at` is undone when the
    /// recipe file comes back); other databases' entries stay. Rows in `ids`
    /// but not `listed` are removed: kept, but inactive.
    package func prune(keeping ids: Set<Int64>, listed: Set<Int64>) {
        let removed = ids.subtracting(listed)
        if removed != removedIDs {
            let before = all()
            removedIDs = removed
            if all() != before { onActiveChange?() }
        }
        var map = rawMap()
        let gone = map.keys.filter { name in
            guard isOurs(name) else { return false }
            guard let id = automationID(of: name) else { return true }
            return !ids.contains(id)
        }
        guard !gone.isEmpty else { return }
        gone.forEach { map.removeValue(forKey: $0) }
        defaults.set(map, forKey: Self.sequencesKey)
    }

    /// Lower-cased; refused unless 1–3 ASCII letters or digits.
    package static func normalized(_ seq: String) throws(KeySequenceError) -> String {
        let lower = seq.lowercased()
        guard (1...maxLength).contains(lower.count),
              lower.allSatisfy({ $0.isASCII && PhysicalKey.keyCode(label: $0) != nil }) else { throw .invalid }
        return lower
    }

    private static func clash(_ seq: String, with others: [Int64: String], names: [Int64: String]) -> KeySequenceError? {
        for (other, held) in others.sorted(by: { $0.key < $1.key }) {
            let name = names[other] ?? "another automation"
            if held == seq { return .duplicate(name: name) }
            if held.hasPrefix(seq) { return .prefix(short: seq, long: held, name: name) }
            if seq.hasPrefix(held) { return .prefix(short: held, long: seq, name: name) }
        }
        return nil
    }

    private func key(_ id: Int64) -> String { prefix + String(id) }

    /// The stored sequences that can run: a removed row's left out.
    private func live() -> [Int64: String] {
        stored().filter { !removedIDs.contains($0.key) }
    }

    private func rawMap() -> [String: String] {
        (defaults.dictionary(forKey: Self.sequencesKey) ?? [:]).compactMapValues { $0 as? String }
    }

    /// `rawMap` without this database's non-canonical keys, for a write.
    private func writableMap() -> [String: String] {
        rawMap().filter { !isOurs($0.key) || automationID(of: $0.key) != nil }
    }

    /// Whether key `name` is this database's: the part before its last `|` is
    /// exactly the path (a path may hold `|` itself, so no prefix match).
    private func isOurs(_ name: String) -> Bool {
        guard let bar = name.lastIndex(of: "|") else { return false }
        return name[..<bar] == databasePath
    }

    /// The automation id of a key of this database, only in its canonical
    /// form (`<path>|5`, not `|05`, `|+5`, `| 5`), so a delete by id always matches.
    private func automationID(of name: String) -> Int64? {
        guard isOurs(name), let bar = name.lastIndex(of: "|") else { return nil }
        let suffix = String(name[name.index(after: bar)...])
        guard let id = Int64(suffix), String(id) == suffix else { return nil }
        return id
    }

    /// This database's well-formed entries; a malformed one is ignored (and pruned later).
    private func stored() -> [Int64: String] {
        var result: [Int64: String] = [:]
        for (name, value) in rawMap() where isOurs(name) {
            guard let id = automationID(of: name), let seq = try? Self.normalized(value) else { continue }
            result[id] = seq
        }
        return result
    }

    // MARK: - Leader

    /// The stored leader, decoded only; nil = turned off. Absent or
    /// unreadable = ⌥Space (logged). A saved combo is never swapped for
    /// ⌥Space: the controller checks it (`validateLeader`) before registering,
    /// so one that a layout switch or a hand edit made invalid shows as refused.
    package var leader: KeyCombo? {
        guard let raw = defaults.string(forKey: Self.leaderKey) else { return .defaultLeader }
        if raw == Self.offValue { return nil }
        guard let combo = try? JSONDecoder().decode(KeyCombo.self, from: Data(raw.utf8)) else {
            NSLog("AutomationKeySequences: unreadable %@ %@ — using ⌥Space", Self.leaderKey, raw)
            return .defaultLeader
        }
        return combo
    }

    /// Refused as a leader: no ⌘/⌃/⌥, or a chord Watchtower or the standard menus use.
    package func validateLeader(_ combo: KeyCombo) throws(KeySequenceError) {
        guard combo.hasCommandControlOrOption else { throw .leaderNeedsModifier }
        guard !Self.systemLeaders.contains(combo) else { throw .reservedBySystem }
        guard !Self.reservedLeaders.contains(combo), !menuShortcuts().contains(combo) else { throw .reservedLeader }
    }

    /// Sets the leader (nil turns it off), refused per `validateLeader`.
    package func setLeader(_ combo: KeyCombo?) throws(KeySequenceError) {
        guard let combo else {
            defaults.set(Self.offValue, forKey: Self.leaderKey)
            return
        }
        try validateLeader(combo)
        let data = (try? JSONEncoder().encode(combo)) ?? Data()
        defaults.set(String(data: data, encoding: .utf8), forKey: Self.leaderKey)
    }

    // MARK: - Chords

    private static let modifierGlyphs: [Character: UInt32] = [
        "⌘": KeyCombo.command, "⌥": KeyCombo.option, "⌃": KeyCombo.control, "⇧": KeyCombo.shift
    ]

    /// The combos a catalog entry's keys name ("⌘Return / ⌃Return", "⌘1–⌘9"); an unknown key is skipped.
    static func chords(_ keys: String) -> [KeyCombo] {
        keys.components(separatedBy: " / ").flatMap { alternative -> [KeyCombo] in
            let ends = alternative.components(separatedBy: "–")
            guard ends.count == 2 else { return chord(alternative).map { [$0] } ?? [] }
            guard let first = chord(ends[0]), let last = chord(ends[1]), first.modifiers == last.modifiers,
                  let low = PhysicalKey.label(keyCode: UInt16(first.keyCode)),
                  let high = PhysicalKey.label(keyCode: UInt16(last.keyCode)),
                  let lowValue = low.asciiValue, let highValue = high.asciiValue, lowValue <= highValue
            else { return [] }
            return (lowValue...highValue).compactMap { value in
                PhysicalKey.keyCode(label: Character(UnicodeScalar(value)))
                    .map { KeyCombo(keyCode: UInt32($0), modifiers: first.modifiers) }
            }
        }
    }

    private static func chord(_ text: String) -> KeyCombo? {
        var modifiers: UInt32 = 0
        var rest = Substring(text)
        while let first = rest.first, let mask = modifierGlyphs[first], rest.count > 1 {
            modifiers |= mask
            rest = rest.dropFirst()
        }
        return KeyCombo.keyCode(name: String(rest)).map { KeyCombo(keyCode: UInt32($0), modifiers: modifiers) }
    }
}
