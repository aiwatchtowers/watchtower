import AppKit
import WebKit

/// Mouse and keyboard of the agent: native events given straight to the web
/// view. Sent through the window they would be lost whenever another app is in
/// front. `injecting` is true exactly while one is being sent.
@MainActor
enum BrowserInput {
    struct Key: Equatable {
        let characters: String
        let code: UInt16
        var shift = false
    }

    /// Clicks at a point of the view, counted from its top left corner.
    static func click(_ point: CGPoint, in instance: BrowserInstance) throws {
        let view = instance.webView
        let place = NSPoint(x: point.x, y: view.isFlipped ? point.y : view.bounds.height - point.y)
        for type in [NSEvent.EventType.leftMouseDown, .leftMouseUp] {
            guard let window = view.window, let event = NSEvent.mouseEvent(
                with: type, location: view.convert(place, to: nil), modifierFlags: [],
                timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber, context: nil,
                eventNumber: 0, clickCount: 1, pressure: type == .leftMouseDown ? 1 : 0
            ) else { throw noWindow }
            instance.inject { type == .leftMouseDown ? view.mouseDown(with: event) : view.mouseUp(with: event) }
        }
    }

    static func press(_ key: Key, in instance: BrowserInstance) throws {
        let view = instance.webView
        keepKeysHere()
        for type in [NSEvent.EventType.keyDown, .keyUp] {
            guard let window = view.window, let event = NSEvent.keyEvent(
                with: type, location: .zero, modifierFlags: key.shift ? .shift : [],
                timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber, context: nil,
                characters: key.characters, charactersIgnoringModifiers: key.characters, isARepeat: false, keyCode: key.code
            ) else { throw noWindow }
            objc_setAssociatedObject(event, &sent, true, .OBJC_ASSOCIATION_RETAIN)
            instance.inject { type == .keyDown ? view.keyDown(with: event) : view.keyUp(with: event) }
        }
    }

    /// WebKit gives a key no page took back to the app, as if it had just been
    /// pressed: to the focused control, the menus, and as a key of the owner's. One
    /// of the agent's ends here.
    private static func keepKeysHere() {
        guard monitor == nil else { return }
        monitor = NSEvent.addLocalMonitorForEvents(matching: [.keyDown, .keyUp]) { event in
            isAgents(event) ? nil : event
        }
    }

    /// Whether a key is one of the agent's, also after WebKit gave it back.
    static func isAgents(_ event: NSEvent) -> Bool { objc_getAssociatedObject(event, &sent) != nil }

    private static var monitor: Any?
    nonisolated(unsafe) private static var sent: UInt8 = 0

    static let noWindow = BrowserWire.Failure(.failed, "the browser has no window to act in yet")

    // MARK: - Keys

    /// The keys that write one character of a text.
    static func key(for character: Character) -> Key {
        if ["\n", "\r\n", "\r"].contains(character) { return enter }
        if character == "\t" { return tab }
        let plain = character.lowercased()
        return Key(characters: String(character), code: codes[plain] ?? 0, shift: character.isUppercase && codes[plain] != nil)
    }

    /// A key by name (`Enter`, `ArrowDown`, `Shift+Tab`) or one character. Nil for
    /// the rest, Command, Control and Option above all: WebKit hands a command key
    /// no page takes to the menu of the app, where Command-Q is Quit.
    static func key(named name: String) -> Key? {
        var name = name
        var shift = false
        if name.count > 6, name.lowercased().hasPrefix("shift+") {
            name = String(name.dropFirst(6))
            shift = true
        }
        if var key = names[name.lowercased()] {
            key.shift = shift
            return key
        }
        // Some letters have a capital of two: "ß" is "SS".
        if shift { name = name.uppercased() }
        guard name.count == 1, let character = name.first else { return nil }
        return key(for: character)
    }

    private static let enter = Key(characters: "\r", code: 36)
    private static let tab = Key(characters: "\t", code: 48)

    private static func function(_ key: Int, _ code: UInt16) -> Key {
        Key(characters: UnicodeScalar(key).map { String(Character($0)) } ?? "", code: code)
    }

    private static let names: [String: Key] = [
        "enter": enter, "return": enter, "tab": tab, "space": Key(characters: " ", code: 49),
        "escape": Key(characters: "\u{1B}", code: 53), "backspace": Key(characters: "\u{7F}", code: 51),
        "delete": function(NSDeleteFunctionKey, 117), "home": function(NSHomeFunctionKey, 115), "end": function(NSEndFunctionKey, 119),
        "pageup": function(NSPageUpFunctionKey, 116), "pagedown": function(NSPageDownFunctionKey, 121),
        "arrowup": function(NSUpArrowFunctionKey, 126), "arrowdown": function(NSDownArrowFunctionKey, 125),
        "arrowleft": function(NSLeftArrowFunctionKey, 123), "arrowright": function(NSRightArrowFunctionKey, 124)
    ]

    /// Where a character sits on a US keyboard, which is what a page reads as
    /// `event.code`.
    private static let codes: [String: UInt16] = [
        "a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9, "b": 11, "q": 12, "w": 13, "e": 14, "r": 15,
        "y": 16, "t": 17, "1": 18, "2": 19, "3": 20, "4": 21, "6": 22, "5": 23, "9": 25, "7": 26, "8": 28, "0": 29, "o": 31, "u": 32,
        "i": 34, "p": 35, "l": 37, "j": 38, "k": 40, "n": 45, "m": 46, " ": 49
    ]
}
