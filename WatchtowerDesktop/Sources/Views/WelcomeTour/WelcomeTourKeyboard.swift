import AppKit
import SwiftUI

/// The welcome tour's hold on the keyboard. SwiftUI's `.disabled` turns
/// off only SwiftUI controls: a terminal, Monaco or a field that had the
/// keyboard when the tour opened would keep it, and type into the hidden
/// main screen. So the tour takes it — its page once ready
/// (`WelcomeTourWebView`), `WelcomeTourKeyboardHolder` while the page loads
/// and in the fallback — and Esc and the page's arrow keys work without a
/// click. Once the tour closes it goes back to the view that had it, when
/// that view still shows and nothing took the keyboard since.
@MainActor
final class WelcomeTourKeyboard {
    /// What had the keyboard when the tour first took it.
    private weak var lender: NSView?
    private weak var window: NSWindow?
    /// The tour's views that took it.
    private let holders = NSHashTable<NSView>.weakObjects()

    /// Gives the keyboard to `view`, one of the tour's; the first call
    /// notes who had it.
    @discardableResult
    func take(in window: NSWindow, for view: NSView) -> Bool {
        if self.window == nil {
            self.window = window
            lender = ownsKeyboard(window.firstResponder) ? nil : Self.view(holding: window.firstResponder)
        }
        holders.add(view)
        return window.makeFirstResponder(view)
    }

    /// The tour is gone: the keyboard back to the lender, if it is still
    /// in the window, shown, and the keyboard is with no one or the tour.
    func handBack() {
        defer {
            window = nil
            lender = nil
        }
        guard let window, let lender, lender.window === window, !lender.isHiddenOrHasHiddenAncestor else { return }
        let current = window.firstResponder
        guard current == nil || current === window || ownsKeyboard(current) else { return }
        window.makeFirstResponder(lender)
    }

    /// `responder` is one of the tour's views or inside one (the web view's
    /// own subviews).
    private func ownsKeyboard(_ responder: NSResponder?) -> Bool {
        var view = responder as? NSView
        while let current = view {
            if holders.contains(current) { return true }
            view = current.superview
        }
        return false
    }

    /// The view behind `responder`: a text field's, when it is the field
    /// editor; nil for the window itself.
    private static func view(holding responder: NSResponder?) -> NSView? {
        if let editor = responder as? NSText, editor.isFieldEditor { return editor.delegate as? NSView }
        return responder as? NSView
    }
}

/// Holds the tour's keyboard while `holds` (the page loading, or the
/// fallback); Esc in it closes the tour, Tab goes nowhere. Laid behind the tour screen, it
/// hands the keyboard back when the screen goes.
struct WelcomeTourKeyboardHolder: NSViewRepresentable {
    let keyboard: WelcomeTourKeyboard
    let holds: Bool
    let onClose: () -> Void

    func makeNSView(context: Context) -> HolderView {
        let view = HolderView()
        update(view)
        return view
    }

    func updateNSView(_ view: HolderView, context: Context) {
        update(view)
    }

    static func dismantleNSView(_ view: HolderView, coordinator: ()) {
        let keyboard = view.keyboard
        // Once SwiftUI has taken the tour down.
        DispatchQueue.main.async { keyboard?.handBack() }
    }

    private func update(_ view: HolderView) {
        view.keyboard = keyboard
        view.onClose = onClose
        view.holds = holds
    }

    final class HolderView: NSView {
        var keyboard: WelcomeTourKeyboard?
        var onClose: (() -> Void)?
        var holds = true {
            didSet { if holds, !oldValue { requestKeyboard() } }
        }

        override var acceptsFirstResponder: Bool { true }
        override var focusRingType: NSFocusRingType {
            get { .none }
            set {}
        }

        override func hitTest(_ point: NSPoint) -> NSView? { nil }

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            requestKeyboard()
        }

        /// After the update that asked for it: SwiftUI may still be
        /// putting the view in place.
        private func requestKeyboard() {
            guard window != nil else { return }
            DispatchQueue.main.async { [weak self] in self?.takeKeyboard() }
        }

        /// Not private: tests call it without waiting a turn.
        func takeKeyboard() {
            guard holds, let window, window.firstResponder !== self else { return }
            keyboard?.take(in: window, for: self)
        }

        override func keyDown(with event: NSEvent) {
            if event.keyCode == 53 { // Esc
                onClose?()
            } else if event.keyCode == 48, holds {
                // Tab and Shift-Tab: the window's key-view loop would walk
                // the keyboard into the page hidden under a slow fallback,
                // or out onto the main screen.
                return
            } else {
                super.keyDown(with: event)
            }
        }

        override func cancelOperation(_ sender: Any?) {
            onClose?()
        }
    }
}
