import AppKit
import Carbon.HIToolbox
import WatchtowerCore

/// The app's menu key equivalents as combos, refused as a leader ("Used by
/// Watchtower"). A menu item names a character, which AppKit matches on the
/// active keyboard layout, so the character is resolved to its physical key
/// (and ⇧) on that layout: `⌘?` is ⇧⌘/ on a US layout, another key on
/// AZERTY. Sequences stay layout-independent (D14); only this check reads
/// the layout. Function-key characters (arrows, F1–F12, ⌫, ⌦, Home, End,
/// Page Up/Down) map to their fixed key codes.
@MainActor
enum MenuKeyEquivalents {
    static func combos(_ menu: NSMenu? = NSApp?.mainMenu, layout: KeyboardLayoutMap? = nil) -> Set<KeyCombo> {
        guard let menu else { return [] }
        return collect(menu, layout: layout ?? .current())
    }

    private static func collect(_ menu: NSMenu, layout: KeyboardLayoutMap) -> Set<KeyCombo> {
        var combos: Set<KeyCombo> = []
        for item in menu.items {
            if let combo = combo(item, layout: layout) { combos.insert(combo) }
            if let submenu = item.submenu { combos.formUnion(collect(submenu, layout: layout)) }
        }
        return combos
    }

    /// An item's key equivalent on `layout`; an upper-case letter implies ⇧ (AppKit's rule).
    static func combo(_ item: NSMenuItem, layout: KeyboardLayoutMap) -> KeyCombo? {
        let key = item.keyEquivalent
        guard key.count == 1, let char = key.first else { return nil }
        let flags = item.keyEquivalentModifierMask
        var shift = flags.contains(.shift) || (char.isUppercase && char.isLetter)
        let code: UInt16
        if let scalar = key.unicodeScalars.first, let fixed = fixedKeys[scalar.value] {
            code = fixed
        } else if let found = layout.key(char.isLetter ? Character(char.lowercased()) : char) {
            code = found.keyCode
            shift = shift || found.shift
        } else {
            return nil
        }
        return KeyCombo(keyCode: UInt32(code), modifiers: KeyCombo.modifiers(
            command: flags.contains(.command), option: flags.contains(.option),
            control: flags.contains(.control), shift: shift))
    }

    /// Characters bound to a key whatever the layout: whitespace and control
    /// characters, and AppKit's function-key characters (`NSUpArrowFunctionKey`…).
    private static let fixedKeys: [UInt32: UInt16] = [
        0x20: 49, 0x0D: 36, 0x03: 76, 0x09: 48, 0x1B: 53, 0x08: 51, 0x7F: 51,
        0xF700: 126, 0xF701: 125, 0xF702: 123, 0xF703: 124,
        0xF704: 122, 0xF705: 120, 0xF706: 99, 0xF707: 118, 0xF708: 96, 0xF709: 97,
        0xF70A: 98, 0xF70B: 100, 0xF70C: 101, 0xF70D: 109, 0xF70E: 103, 0xF70F: 111,
        0xF728: 117, 0xF729: 115, 0xF72B: 119, 0xF72C: 116, 0xF72D: 121
    ]
}

/// Which physical key (and whether ⇧) types a character on a keyboard
/// layout. `current()` reads the active ASCII-capable layout (the one AppKit
/// matches key equivalents on — US under a Russian input source, AZERTY on a
/// French Mac) through `UCKeyTranslate`; tests build one from a map.
struct KeyboardLayoutMap {
    struct Key: Equatable {
        let keyCode: UInt16
        let shift: Bool
    }

    private let keys: [Character: Key]

    init(_ keys: [Character: Key]) {
        self.keys = keys
    }

    /// The key typing `char`; a character the layout lacks (or an unreadable layout) falls back to the US key.
    func key(_ char: Character) -> Key? {
        keys[char] ?? Self.us(char)
    }

    /// The US layout: the letter, digit and punctuation keys `KeyCombo` names, and their ⇧ characters.
    private static func us(_ char: Character) -> Key? {
        if let code = KeyCombo.keyCode(name: String(char)) { return Key(keyCode: code, shift: false) }
        guard let base = usShifted[char], let code = KeyCombo.keyCode(name: String(base)) else { return nil }
        return Key(keyCode: code, shift: true)
    }

    private static let usShifted: [Character: Character] = [
        "!": "1", "@": "2", "#": "3", "$": "4", "%": "5", "^": "6", "&": "7", "*": "8", "(": "9", ")": "0",
        "_": "-", "+": "=", "{": "[", "}": "]", "|": "\\", ":": ";", "\"": "'", "<": ",", ">": ".", "?": "/",
        "~": "`"
    ]

    /// The active layout, unshifted characters first (a character both ways keeps its plain key).
    static func current() -> Self {
        guard let source = TISCopyCurrentASCIICapableKeyboardLayoutInputSource()?.takeRetainedValue(),
              let raw = TISGetInputSourceProperty(source, kTISPropertyUnicodeKeyLayoutData) else {
            return Self([:])
        }
        let data = Unmanaged<CFData>.fromOpaque(raw).takeUnretainedValue() as Data
        var keys: [Character: Key] = [:]
        data.withUnsafeBytes { buffer in
            guard let layout = buffer.baseAddress?.assumingMemoryBound(to: UCKeyboardLayout.self) else { return }
            for shift in [false, true] {
                for code in UInt16(0)..<128 {
                    guard let char = translate(layout, code: code, shift: shift), keys[char] == nil else { continue }
                    keys[char] = Key(keyCode: code, shift: shift)
                }
            }
        }
        return Self(keys)
    }

    private static func translate(_ layout: UnsafePointer<UCKeyboardLayout>, code: UInt16, shift: Bool) -> Character? {
        var deadKeys: UInt32 = 0
        var length = 0
        var chars = [UniChar](repeating: 0, count: 4)
        let status = UCKeyTranslate(
            layout, code, UInt16(kUCKeyActionDisplay), shift ? UInt32(shiftKey >> 8) & 0xFF : 0,
            UInt32(LMGetKbdType()), OptionBits(kUCKeyTranslateNoDeadKeysBit), &deadKeys, chars.count, &length, &chars
        )
        guard status == noErr, length == 1 else { return nil }
        let text = String(utf16CodeUnits: chars, count: length)
        guard let char = text.first, !char.isWhitespace, char.asciiValue.map({ $0 >= 0x20 }) ?? true else { return nil }
        return char
    }
}
