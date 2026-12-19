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

    private static let suppressFocus = NSSelectorFromString("_setShouldSuppressFirstResponderChanges:")

    /// Whether the page may make itself the keyboard's target. A click of the owner's
    /// does that in any case. Not public: without it a page always may.
    var mayTakeKeyboard = true {
        didSet {
            guard responds(to: Self.suppressFocus) else { return }
            typealias Setter = @convention(c) (AnyObject, Selector, Bool) -> Void
            unsafeBitCast(method(for: Self.suppressFocus), to: Setter.self)(self, Self.suppressFocus, !mayTakeKeyboard)
        }
    }
}
