import AppKit
import WebKit

/// The page of one browser. Tells its browser of every press of a mouse button or a
/// key that is not the agent's, before the page gets it.
///
/// While the agent has the wheel a page cannot make itself the keyboard's target: the
/// owner may be writing next to it. Text of the agent's needs no keyboard focus.
@MainActor
final class BrowserWebView: WKWebView {
    weak var browser: BrowserInstance?
    /// WebKit hands a key back that no page took, as the same event.
    private weak var lastKey: NSEvent?

    override func mouseDown(with event: NSEvent) {
        ownerPressed()
        super.mouseDown(with: event)
    }

    override func rightMouseDown(with event: NSEvent) {
        ownerPressed()
        super.rightMouseDown(with: event)
    }

    override func otherMouseDown(with event: NSEvent) {
        ownerPressed()
        super.otherMouseDown(with: event)
    }

    override func keyDown(with event: NSEvent) {
        ownerPressed(key: event)
        super.keyDown(with: event)
    }

    /// Command keys come here and not to `keyDown`, also those meant for another view
    /// or a menu. Only those that change a page count.
    override func performKeyEquivalent(with event: NSEvent) -> Bool {
        if event.type == .keyDown, event.modifierFlags.contains(.command), hasKeyboard,
           ["v", "x", "z", "\r"].contains(event.charactersIgnoringModifiers?.lowercased()) {
            ownerPressed(key: event)
        }
        return super.performKeyEquivalent(with: event)
    }

    private func ownerPressed(key event: NSEvent? = nil) {
        guard let browser, !browser.injecting else { return }
        if let event {
            guard event !== lastKey, !BrowserInput.isAgents(event) else { return }
            lastKey = event
        }
        browser.ownerPressed()
    }

    /// Whether what is typed goes to this page.
    var hasKeyboard: Bool { (window?.firstResponder as? NSView)?.isDescendant(of: self) ?? false }

    /// A sign-in window lies over the page: the page gives the keyboard up and cannot
    /// take it back, neither by a click nor by a script of its own (inner views
    /// included), so what the owner types never reaches a page out of sight. Leaves
    /// `mayTakeKeyboard` as it is, so the page has its old rule again once uncovered,
    /// whoever took or gave the wheel meanwhile.
    var isCovered = false {
        didSet {
            suppressFocus()
            guard isCovered, hasKeyboard else { return }
            window?.makeFirstResponder(nil)
        }
    }

    override var acceptsFirstResponder: Bool { !isCovered && super.acceptsFirstResponder }

    override func becomeFirstResponder() -> Bool {
        guard !isCovered else { return false }
        return super.becomeFirstResponder()
    }

    private static let suppressFocus = NSSelectorFromString("_setShouldSuppressFirstResponderChanges:")

    /// Whether the page may make itself the keyboard's target. A click of the owner's
    /// does that in any case. Not public: without it a page always may.
    var mayTakeKeyboard = true {
        didSet { suppressFocus() }
    }

    /// The page's own focus changes are shut while it may not take the keyboard or is covered.
    private func suppressFocus() {
        guard responds(to: Self.suppressFocus) else { return }
        typealias Setter = @convention(c) (AnyObject, Selector, Bool) -> Void
        unsafeBitCast(method(for: Self.suppressFocus), to: Setter.self)(self, Self.suppressFocus, !mayTakeKeyboard || isCovered)
    }

    private static let detectCover = NSSelectorFromString("_setWindowOcclusionDetectionEnabled:")
    /// Once for the app, not for every page.
    private static let tellOfSleep: Void = BrowserSocketServer.log.error(
        "agent browser: WebKit has no switch for covered windows; pages out of sight sleep: no animation frames"
    )

    /// Whether the page sleeps while macOS counts its window as covered, as that of a
    /// page nobody looks at is. Not public: without `setter` it always does. Timers and
    /// input go on then, animation frames stop, and every command still ends in its
    /// time. Says whether it could be set.
    @discardableResult
    func stopsWhenCovered(_ stops: Bool, by setter: Selector = BrowserWebView.detectCover) -> Bool {
        guard responds(to: setter) else {
            _ = Self.tellOfSleep
            return false
        }
        typealias Setter = @convention(c) (AnyObject, Selector, Bool) -> Void
        unsafeBitCast(method(for: setter), to: Setter.self)(self, setter, stops)
        return true
    }
}
